package server

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gorilla/websocket"
	"plumedesk/proto"
)

const (
	maxKnownDevices       = 256
	broadcastWriteTimeout = 2 * time.Second
)

type Config struct {
	ServerName         string
	AccountName        string
	Version            string
	TLSMode            string
	Password           string
	PasswordHash       string
	MustChangePassword bool
	SessionSecret      string
	TokenGen           int64
	HostToken          string
	HostTokenHash      string
	AllowedOrigins     []string
	TrustedProxyIPs    []string
	TOTPSecret         string
	TOTPRecoveryHashes []string
	TURNIP             string
	TURNPort           int
	TURNSecret         string
	STUNURLs           []string
	RateLimiter        *LoginRateLimiter
	Audit              *AuditLogger
	KnownDevices       []KnownDevice
	OnDevicesChange    func([]KnownDevice)
	OnConfigChange     func(func(*FileConfig))
	OnConfigChangeErr  func(func(*FileConfig)) error
}

type peer struct {
	id               string
	role             string
	ip               string
	conn             *websocket.Conn
	writeMu          sync.Mutex
	lastBroadcastSeq uint64
	deviceName       string
	macAddress       string
	width            int
	height           int
	encoder          string
	hevcSupported    bool
	busy             bool
	sessionID        string
}

func (p *peer) send(msg proto.SignalMsg) error {
	p.writeMu.Lock()
	defer p.writeMu.Unlock()
	_ = p.conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
	return p.conn.WriteJSON(msg)
}

func (p *peer) sendPreparedSeq(seq uint64, pm *websocket.PreparedMessage, timeout time.Duration) error {
	p.writeMu.Lock()
	if seq < p.lastBroadcastSeq {
		p.writeMu.Unlock()
		return nil
	}
	p.lastBroadcastSeq = seq
	_ = p.conn.SetWriteDeadline(time.Now().Add(timeout))
	err := p.conn.WritePreparedMessage(pm)
	p.writeMu.Unlock()
	if err != nil {
		_ = p.conn.Close()
	}
	return err
}

type session struct {
	id        string
	host      *peer
	client    *peer
	startedAt time.Time
}

// Hub coordinates WebSocket signaling between hosts and web/mobile clients.
type Hub struct {
	cfg            Config
	customSTUN     bool
	upgrader       websocket.Upgrader
	trustedProxies []netip.Prefix
	authSem        chan struct{}
	totpReplay     *TOTPReplayGuard
	totpLimiter    *LoginRateLimiter
	saveMu         sync.Mutex
	saveWG         sync.WaitGroup

	authMu             sync.RWMutex
	serverName         string
	accountName        string
	version            string
	tlsMode            string
	password           string
	passwordHash       string
	hostToken          string
	hostTokenHash      string
	mustChangePassword bool
	totpSecret         string
	pendingTOTPSecret  string
	totpRecoveryHashes []string
	sessionSecret      string
	turnIP             string
	tokenGen           int64
	revokedTokens      map[string]int64

	updateMu     sync.Mutex
	updateStatus serverUpdateStatus

	mu           sync.RWMutex
	broadcastSeq atomic.Uint64
	hosts        map[string]*peer
	clients      map[string]*peer
	sessions     map[string]*session
	known        map[string]KnownDevice // keyed by MAC (upper) or device_name
}

func NewHub(cfg Config) *Hub {
	customSTUN := len(cfg.STUNURLs) > 0
	if cfg.ServerName == "" {
		cfg.ServerName = DefaultServerName
	}
	if cfg.AccountName == "" {
		cfg.AccountName = DefaultAccountName
	}
	if cfg.Version == "" {
		cfg.Version = "dev"
	}
	if cfg.TLSMode == "" {
		cfg.TLSMode = "off"
	}
	sessSec := cfg.SessionSecret
	if sessSec == "" {
		var b [32]byte
		_, _ = rand.Read(b[:])
		sessSec = hex.EncodeToString(b[:])
	}
	known := make(map[string]KnownDevice, len(cfg.KnownDevices))
	for _, kd := range cfg.KnownDevices {
		key := knownDeviceKey(kd.MACAddress, kd.DeviceName, kd.DeviceID)
		known[key] = kd
	}
	semCap := runtime.NumCPU() * 2
	if semCap < 4 {
		semCap = 4
	}
	trusted, err := ParseTrustedProxies(cfg.TrustedProxyIPs)
	if err != nil {
		log.Printf("[signal] warning: invalid trusted_proxy_ips config: %v", err)
	}
	recCopy := append([]string(nil), cfg.TOTPRecoveryHashes...)
	initGen := int64(1)
	if cfg.TokenGen > 1 {
		initGen = cfg.TokenGen
	}
	h := &Hub{
		cfg:                cfg,
		customSTUN:         customSTUN,
		trustedProxies:     trusted,
		authSem:            make(chan struct{}, semCap),
		totpReplay:         NewTOTPReplayGuard(),
		totpLimiter:        NewLoginRateLimiter(10, 5*time.Minute),
		serverName:         cfg.ServerName,
		accountName:        cfg.AccountName,
		version:            cfg.Version,
		tlsMode:            cfg.TLSMode,
		password:           cfg.Password,
		passwordHash:       cfg.PasswordHash,
		hostToken:          cfg.HostToken,
		hostTokenHash:      cfg.HostTokenHash,
		mustChangePassword: cfg.MustChangePassword,
		totpSecret:         strings.TrimSpace(cfg.TOTPSecret),
		totpRecoveryHashes: recCopy,
		sessionSecret:      sessSec,
		turnIP:             strings.TrimSpace(cfg.TURNIP),
		tokenGen:           initGen,
		revokedTokens:      make(map[string]int64),
		updateStatus: serverUpdateStatus{
			State:          "idle",
			CurrentVersion: cfg.Version,
			InDocker:       IsRunningInDocker(),
			CanAutoRestart: CachedSystemdServiceActive("plume-server"),
			GOOS:           runtime.GOOS,
			GOARCH:         runtime.GOARCH,
			UpdatedAt:      time.Now().Unix(),
		},
		hosts:    make(map[string]*peer),
		clients:  make(map[string]*peer),
		sessions: make(map[string]*session),
		known:    known,
	}
	h.upgrader = websocket.Upgrader{
		CheckOrigin: h.checkOrigin,
	}
	return h
}

func checkWSOrigin(r *http.Request, allowed []string) bool {
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	if origin == "" {
		// Native host agent and non-browser clients do not send Origin.
		return true
	}
	if strings.EqualFold(origin, "capacitor://localhost") {
		return true
	}
	u, err := url.Parse(origin)
	if err != nil || u.Host == "" {
		return false
	}
	if strings.EqualFold(u.Host, r.Host) {
		return true
	}
	if strings.EqualFold(u.Hostname(), "wails.localhost") || strings.EqualFold(u.Hostname(), "appassets.androidplatform.net") {
		return true
	}
	if (strings.EqualFold(u.Scheme, "http") || strings.EqualFold(u.Scheme, "https")) &&
		(u.Hostname() == "127.0.0.1" || strings.EqualFold(u.Hostname(), "localhost")) {
		return true
	}
	for _, a := range allowed {
		a = strings.TrimSpace(a)
		if a == "" {
			continue
		}
		if strings.EqualFold(origin, a) || strings.EqualFold(u.Host, a) {
			return true
		}
	}
	return false
}

func (h *Hub) checkOrigin(r *http.Request) bool {
	if checkWSOrigin(r, h.cfg.AllowedOrigins) {
		return true
	}
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	h.cfg.Audit.Log(AuditEvent{Event: "ws_origin_rejected", IP: resolveClientIP(r, h.trustedProxies), Detail: origin})
	return false
}

func sanitizeLabel(s string, maxRunes int) string {
	s = strings.TrimSpace(s)
	var b strings.Builder
	count := 0
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			continue
		}
		if count >= maxRunes {
			break
		}
		b.WriteRune(r)
		count++
	}
	return strings.TrimSpace(b.String())
}

func clampDim(v int) int {
	if v < 0 {
		return 0
	}
	if v > 16384 {
		return 16384
	}
	return v
}

func knownDeviceKey(mac, name, fallbackID string) string {
	if m := strings.ToUpper(strings.TrimSpace(mac)); m != "" {
		return "mac:" + m
	}
	if n := strings.TrimSpace(name); n != "" {
		return "name:" + n
	}
	return "id:" + fallbackID
}

// TOTPRequired reports whether client logins require a 6-digit TOTP code.
func (h *Hub) TOTPRequired() bool {
	h.authMu.RLock()
	defer h.authMu.RUnlock()
	return strings.TrimSpace(h.totpSecret) != ""
}

// MustChangePassword reports whether the server still requires changing the default password.
func (h *Hub) MustChangePassword() bool {
	h.authMu.RLock()
	defer h.authMu.RUnlock()
	return h.mustChangePassword
}

func clientIP(remoteAddr string) string {
	host, _, err := net.SplitHostPort(remoteAddr)
	if err != nil {
		return remoteAddr
	}
	return host
}

// ParseTrustedProxies parses single IP addresses or CIDR blocks (supporting comma-separated strings).
func ParseTrustedProxies(entries []string) ([]netip.Prefix, error) {
	var prefixes []netip.Prefix
	for _, entry := range entries {
		for _, part := range strings.Split(entry, ",") {
			s := strings.TrimSpace(part)
			if s == "" {
				continue
			}
			if strings.Contains(s, "/") {
				p, err := netip.ParsePrefix(s)
				if err != nil {
					return nil, fmt.Errorf("invalid trusted proxy cidr %q: %w", s, err)
				}
				if p.Addr().Is4In6() && p.Bits() >= 96 {
					p = netip.PrefixFrom(p.Addr().Unmap(), p.Bits()-96)
				}
				prefixes = append(prefixes, p.Masked())
				continue
			}
			addr, err := netip.ParseAddr(s)
			if err != nil {
				return nil, fmt.Errorf("invalid trusted proxy ip %q: %w", s, err)
			}
			addr = addr.Unmap()
			prefixes = append(prefixes, netip.PrefixFrom(addr, addr.BitLen()))
		}
	}
	return prefixes, nil
}

func isTrustedProxy(addr netip.Addr, trusted []netip.Prefix) bool {
	addr = addr.Unmap()
	for _, p := range trusted {
		if p.Contains(addr) {
			return true
		}
	}
	return false
}

// resolveClientIP returns the real client IP for rate limiting and auditing.
// Proxy headers (X-Real-IP, X-Forwarded-For) are honored ONLY when r.RemoteAddr
// matches one of the configured trusted proxy prefixes.
func resolveClientIP(r *http.Request, trusted []netip.Prefix) string {
	rawRemote := clientIP(r.RemoteAddr)
	remoteAddr, err := netip.ParseAddr(rawRemote)
	if err != nil {
		return rawRemote
	}
	remoteAddr = remoteAddr.Unmap()
	if len(trusted) == 0 || !isTrustedProxy(remoteAddr, trusted) {
		return remoteAddr.String()
	}

	if xri := strings.TrimSpace(r.Header.Get("X-Real-IP")); xri != "" {
		if addr, err := netip.ParseAddr(xri); err == nil {
			return addr.Unmap().String()
		}
	}

	var xffParts []string
	for _, header := range r.Header.Values("X-Forwarded-For") {
		for _, part := range strings.Split(header, ",") {
			if s := strings.TrimSpace(part); s != "" {
				xffParts = append(xffParts, s)
			}
		}
	}
	for i := len(xffParts) - 1; i >= 0; i-- {
		addr, err := netip.ParseAddr(xffParts[i])
		if err != nil {
			break
		}
		addr = addr.Unmap()
		if !isTrustedProxy(addr, trusted) {
			return addr.String()
		}
	}

	return remoteAddr.String()
}

func randID(prefix string) string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return prefix + hex.EncodeToString(b[:])
}

func (h *Hub) buildICEServers(userID string) []proto.ICEServer {
	h.authMu.RLock()
	turnIP := h.turnIP
	h.authMu.RUnlock()
	var list []proto.ICEServer
	if h.customSTUN {
		list = append(list, proto.ICEServer{URLs: h.cfg.STUNURLs})
	} else if turnIP != "" && h.cfg.TURNPort > 0 {
		list = append(list, proto.ICEServer{URLs: []string{fmt.Sprintf("stun:%s:%d", turnIP, h.cfg.TURNPort)}})
	} else {
		list = append(list, proto.ICEServer{URLs: []string{"stun:stun.miwifi.com:3478", "stun:stun.l.google.com:19302"}})
	}
	if turnIP != "" && h.cfg.TURNPort > 0 && h.cfg.TURNSecret != "" {
		user, cred := GenerateTURNCredentials(h.cfg.TURNSecret, userID, 2*time.Hour)
		list = append(list, proto.ICEServer{
			URLs: []string{
				fmt.Sprintf("turn:%s:%d?transport=udp", turnIP, h.cfg.TURNPort),
				fmt.Sprintf("turn:%s:%d?transport=tcp", turnIP, h.cfg.TURNPort),
			},
			Username:   user,
			Credential: cred,
		})
	}
	return list
}

func (h *Hub) ServeWS(w http.ResponseWriter, r *http.Request) {
	conn, err := h.upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer conn.Close()

	// Tight limits prior to authentication.
	conn.SetReadLimit(4096)
	_ = conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	writeWSErr := func(msg proto.SignalMsg) {
		_ = conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
		_ = conn.WriteJSON(msg)
	}

	// First message MUST be auth. Read it before checking rate limit so the socket
	// receive buffer is drained and Windows delivers auth_err without a TCP RST.
	var authMsg proto.SignalMsg
	if err := conn.ReadJSON(&authMsg); err != nil || authMsg.Type != proto.MsgAuth {
		writeWSErr(proto.SignalMsg{Type: proto.MsgAuthErr, Message: "authentication required"})
		return
	}

	ip := resolveClientIP(r, h.trustedProxies)
	now := time.Now()
	if h.cfg.RateLimiter != nil {
		if ok, retry := h.cfg.RateLimiter.Allow(ip, now); !ok {
			secs := int(retry.Seconds())
			if secs < 1 {
				secs = 1
			}
			h.cfg.Audit.Log(AuditEvent{Event: "auth_banned", IP: ip, Detail: fmt.Sprintf("retry_after=%ds", secs)})
			writeWSErr(proto.SignalMsg{
				Type:    proto.MsgAuthErr,
				Message: fmt.Sprintf("尝试次数过多，请 %d 秒后再试", secs),
			})
			_ = conn.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.ClosePolicyViolation, "rate limited"), time.Now().Add(time.Second))
			return
		}
	}

	role := authMsg.Role
	if role != proto.RoleHost && role != proto.RoleClient {
		writeWSErr(proto.SignalMsg{Type: proto.MsgAuthErr, Message: "invalid role"})
		return
	}

	totpReq := h.TOTPRequired()
	if role == proto.RoleClient && strings.HasPrefix(authMsg.Token, sessionTokenPrefix) {
		claims, ok := h.verifySessionToken(authMsg.Token)
		if !ok {
			if h.cfg.RateLimiter != nil {
				_, _ = h.cfg.RateLimiter.RecordFailure(ip, time.Now())
			}
			h.cfg.Audit.Log(AuditEvent{Event: "auth_fail", IP: ip, Role: role, Detail: "invalid_session_token"})
			writeWSErr(proto.SignalMsg{Type: proto.MsgAuthErr, Code: "token_invalid", Message: "会话已过期，请重新登录"})
			return
		}
		if claims.Scope != tokenScopeFull || h.MustChangePassword() {
			writeWSErr(proto.SignalMsg{Type: proto.MsgAuthErr, Code: "must_change_password", Message: "首次登录请先修改默认密码"})
			return
		}
	} else {
		if role == proto.RoleClient && totpReq {
			if ok, retry := h.totpLimiter.Allow("__global_totp__", now); !ok {
				secs := int(retry.Seconds())
				if secs < 1 {
					secs = 1
				}
				h.cfg.Audit.Log(AuditEvent{Event: "auth_totp_global_limited", IP: ip, Role: role, Detail: fmt.Sprintf("retry_after=%ds", secs)})
				writeWSErr(proto.SignalMsg{
					Type:    proto.MsgAuthErr,
					Message: fmt.Sprintf("全局动态验证码错误次数过多，请 %d 秒后再试", secs),
				})
				return
			}
		}

		// Snapshot auth credentials under lock so concurrent password/2FA changes are race-free.
		h.authMu.RLock()
		plainPW, hashPW := h.password, h.passwordHash
		plainHT, hashHT := h.hostToken, h.hostTokenHash
		totpSecret := h.totpSecret
		mustChange := h.mustChangePassword
		h.authMu.RUnlock()

		// Bound concurrent bcrypt verifications to mitigate CPU exhaustion.
		semTimer := time.NewTimer(5 * time.Second)
		select {
		case h.authSem <- struct{}{}:
			semTimer.Stop()
		case <-semTimer.C:
			h.cfg.Audit.Log(AuditEvent{Event: "auth_busy", IP: ip, Role: role})
			writeWSErr(proto.SignalMsg{Type: proto.MsgAuthErr, Message: "服务器繁忙，请稍后重试"})
			return
		case <-r.Context().Done():
			semTimer.Stop()
			return
		}

		// Re-check rate limits after queuing on authSem.
		reNow := time.Now()
		if h.cfg.RateLimiter != nil {
			if ok, retry := h.cfg.RateLimiter.Allow(ip, reNow); !ok {
				<-h.authSem
				secs := int(retry.Seconds())
				if secs < 1 {
					secs = 1
				}
				h.cfg.Audit.Log(AuditEvent{Event: "auth_banned", IP: ip, Role: role, Detail: fmt.Sprintf("retry_after=%ds", secs)})
				writeWSErr(proto.SignalMsg{
					Type:    proto.MsgAuthErr,
					Message: fmt.Sprintf("尝试次数过多，请 %d 秒后再试", secs),
				})
				_ = conn.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.ClosePolicyViolation, "rate limited"), time.Now().Add(time.Second))
				return
			}
		}
		if role == proto.RoleClient && totpSecret != "" {
			if ok, retry := h.totpLimiter.Allow("__global_totp__", reNow); !ok {
				<-h.authSem
				secs := int(retry.Seconds())
				if secs < 1 {
					secs = 1
				}
				h.cfg.Audit.Log(AuditEvent{Event: "auth_totp_global_limited", IP: ip, Role: role, Detail: fmt.Sprintf("retry_after=%ds", secs)})
				writeWSErr(proto.SignalMsg{
					Type:    proto.MsgAuthErr,
					Message: fmt.Sprintf("全局动态验证码错误次数过多，请 %d 秒后再试", secs),
				})
				return
			}
		}

		var pwOK bool
		if role == proto.RoleHost && (plainHT != "" || hashHT != "") {
			pwOK = VerifyPassword(plainHT, hashHT, authMsg.Token)
		} else {
			pwOK = VerifyPassword(plainPW, hashPW, authMsg.Token)
		}
		<-h.authSem

		if !pwOK {
			banned, retry := false, time.Duration(0)
			if h.cfg.RateLimiter != nil {
				banned, retry = h.cfg.RateLimiter.RecordFailure(ip, time.Now())
			}
			h.cfg.Audit.Log(AuditEvent{Event: "auth_fail", IP: ip, Role: role, Detail: "bad_password"})
			msg := "密码错误"
			if banned {
				msg = fmt.Sprintf("密码错误次数过多，已临时封禁 %d 秒", int(retry.Seconds()))
			}
			writeWSErr(proto.SignalMsg{Type: proto.MsgAuthErr, Message: msg})
			return
		}

		if role == proto.RoleClient && mustChange {
			writeWSErr(proto.SignalMsg{
				Type:    proto.MsgAuthErr,
				Code:    "must_change_password",
				Message: "首次登录请先修改默认密码",
			})
			return
		}

		if role == proto.RoleClient && totpSecret != "" {
			if !h.totpReplay.Consume(totpSecret, authMsg.TOTP, time.Now()) {
				banned, retry := false, time.Duration(0)
				if h.cfg.RateLimiter != nil {
					banned, retry = h.cfg.RateLimiter.RecordFailure(ip, time.Now())
				}
				_, _ = h.totpLimiter.RecordFailure("__global_totp__", time.Now())
				h.cfg.Audit.Log(AuditEvent{Event: "auth_fail", IP: ip, Role: role, Detail: "bad_or_replayed_totp"})
				msg := "动态验证码 (TOTP) 错误或已使用"
				if banned {
					msg = fmt.Sprintf("验证失败次数过多，已临时封禁 %d 秒", int(retry.Seconds()))
				}
				writeWSErr(proto.SignalMsg{Type: proto.MsgAuthErr, Message: msg})
				return
			}
			h.totpLimiter.RecordSuccess("__global_totp__")
		}

		// Only clear per-IP failure count when full auth (including TOTP when enabled) succeeds.
		// This prevents an attacker with the shared password from resetting TOTP lockout via role="host".
		if h.cfg.RateLimiter != nil && (role == proto.RoleClient || totpSecret == "") {
			h.cfg.RateLimiter.RecordSuccess(ip)
		}
	}

	conn.SetReadLimit(256 * 1024)

	p := &peer{
		id:   randID(role + "_"),
		role: role,
		ip:   ip,
		conn: conn,
	}

	h.mu.Lock()
	if role == proto.RoleHost {
		h.hosts[p.id] = p
	} else {
		h.clients[p.id] = p
	}
	h.mu.Unlock()

	defer h.removePeer(p)

	if err := p.send(proto.SignalMsg{
		Type:       proto.MsgAuthOK,
		DeviceID:   p.id,
		ICEServers: h.buildICEServers(p.id),
	}); err != nil {
		return
	}

	if role == proto.RoleClient {
		_ = p.send(proto.SignalMsg{
			Type:    proto.MsgDeviceList,
			Devices: h.snapshotDevices(),
		})
	}

	h.cfg.Audit.Log(AuditEvent{Event: "auth_ok", IP: ip, Role: role, DeviceID: p.id})
	log.Printf("[signal] %s connected: %s (%s)", role, p.id, ip)

	_ = conn.SetReadDeadline(time.Now().Add(90 * time.Second))
	conn.SetPongHandler(func(string) error {
		return conn.SetReadDeadline(time.Now().Add(90 * time.Second))
	})

	for {
		_, data, err := conn.ReadMessage()
		if err != nil {
			break
		}
		_ = conn.SetReadDeadline(time.Now().Add(90 * time.Second))

		var msg proto.SignalMsg
		if err := json.Unmarshal(data, &msg); err != nil {
			continue
		}
		h.handleMessage(p, msg)
	}
}

func (h *Hub) handleMessage(p *peer, msg proto.SignalMsg) {
	switch msg.Type {
	case proto.MsgPing:
		_ = p.send(proto.SignalMsg{Type: proto.MsgPong})

	case proto.MsgDeviceList:
		if p.role != proto.RoleClient {
			return
		}
		_ = p.send(proto.SignalMsg{
			Type:    proto.MsgDeviceList,
			Devices: h.snapshotDevices(),
		})

	case proto.MsgHostRegister:
		if p.role != proto.RoleHost {
			return
		}
		cleanName := sanitizeLabel(msg.DeviceName, 64)
		cleanEncoder := sanitizeLabel(msg.Encoder, 64)
		cleanMAC := ""
		if rawMAC := strings.TrimSpace(msg.MACAddress); rawMAC != "" {
			if hw, err := net.ParseMAC(rawMAC); err == nil && len(hw) == 6 {
				cleanMAC = strings.ToUpper(hw.String())
			}
		}
		cleanW := clampDim(msg.Width)
		cleanH := clampDim(msg.Height)

		var staleHosts []*peer
		h.mu.Lock()
		p.deviceName = cleanName
		p.macAddress = cleanMAC
		p.width = cleanW
		p.height = cleanH
		p.encoder = cleanEncoder
		p.hevcSupported = msg.HEVCSupported
		key := knownDeviceKey(p.macAddress, p.deviceName, p.id)
		if cleanMAC != "" {
			for oid, old := range h.hosts {
				if old != p && knownDeviceKey(old.macAddress, old.deviceName, old.id) == key {
					delete(h.hosts, oid)
					staleHosts = append(staleHosts, old)
				}
			}
		}
		prev, exists := h.known[key]
		if !exists && len(h.known) >= maxKnownDevices {
			h.evictOldestOfflineKnownLocked()
		}
		kd := KnownDevice{
			DeviceID:      p.id,
			DeviceName:    p.deviceName,
			Note:          prev.Note,
			Group:         prev.Group,
			MACAddress:    p.macAddress,
			Width:         p.width,
			Height:        p.height,
			Encoder:       p.encoder,
			HEVCSupported: p.hevcSupported,
			LastSeen:      time.Now().Unix(),
		}
		if kd.MACAddress == "" {
			kd.MACAddress = prev.MACAddress
		}
		h.known[key] = kd
		h.mu.Unlock()

		for _, old := range staleHosts {
			log.Printf("[signal] evicting duplicate host %s replaced by %s (mac=%s)", old.id, p.id, cleanMAC)
			_ = old.conn.Close()
		}

		h.persistDevicesAsync()
		h.cfg.Audit.Log(AuditEvent{Event: "host_register", IP: p.ip, Role: p.role, DeviceID: p.id, Detail: fmt.Sprintf("name=%s mac=%s", cleanName, p.macAddress)})
		log.Printf("[signal] host registered: %s name=%q mac=%q %dx%d enc=%q hevc=%v", p.id, cleanName, p.macAddress, cleanW, cleanH, cleanEncoder, msg.HEVCSupported)
		h.broadcastDevices()

	case proto.MsgWOL:
		if p.role != proto.RoleClient {
			return
		}
		h.handleWOL(p, msg)

	case proto.MsgSessionStart:
		if p.role != proto.RoleClient {
			return
		}
		h.startSession(p, msg.TargetID, msg.Codec, msg.Purpose, msg.Force)

	case proto.MsgSessionStop:
		h.stopSession(msg.SessionID, p, "对端已断开")

	case proto.MsgOffer, proto.MsgAnswer, proto.MsgICE:
		h.relaySessionMsg(p, msg)
	}
}

func (h *Hub) handleWOL(client *peer, msg proto.SignalMsg) {
	mac := strings.TrimSpace(msg.MACAddress)
	if mac == "" && msg.DeviceID != "" {
		h.mu.RLock()
		for _, kd := range h.known {
			if kd.DeviceID == msg.DeviceID && kd.MACAddress != "" {
				mac = kd.MACAddress
				break
			}
		}
		h.mu.RUnlock()
	}
	okFlag := false
	if mac == "" {
		_ = client.send(proto.SignalMsg{Type: proto.MsgWOLResult, DeviceID: msg.DeviceID, OK: &okFlag, Message: "该设备未记录 MAC 地址，无法发送 WOL 唤醒包"})
		return
	}
	if err := SendWOL(mac, ""); err != nil {
		h.cfg.Audit.Log(AuditEvent{Event: "wol_fail", IP: client.ip, Role: client.role, DeviceID: msg.DeviceID, Detail: err.Error()})
		_ = client.send(proto.SignalMsg{Type: proto.MsgWOLResult, DeviceID: msg.DeviceID, MACAddress: mac, OK: &okFlag, Message: "WOL 发送失败: " + err.Error()})
		return
	}
	okFlag = true
	h.cfg.Audit.Log(AuditEvent{Event: "wol_sent", IP: client.ip, Role: client.role, DeviceID: msg.DeviceID, Detail: "mac=" + mac})
	_ = client.send(proto.SignalMsg{Type: proto.MsgWOLResult, DeviceID: msg.DeviceID, MACAddress: mac, OK: &okFlag, Message: fmt.Sprintf("已发送 WOL 唤醒包至 %s", mac)})
}

func (h *Hub) startSession(client *peer, hostID, codec, purpose string, force bool) {
	if purpose != proto.SessionPurposeFile {
		purpose = ""
	}
	h.mu.Lock()
	host, ok := h.hosts[hostID]
	if !ok {
		h.mu.Unlock()
		_ = client.send(proto.SignalMsg{Type: proto.MsgError, Message: "目标设备不在线"})
		return
	}
	var (
		kickedClient   *peer
		kickedClientID string
		kickedDur      int64
		kickedHostID   string
		oldHostSID     string

		prevOther  *peer
		prevDur    int64
		prevHostID string
		prevSID    string
	)
	if host.busy && host.sessionID != client.sessionID {
		if !force {
			h.mu.Unlock()
			_ = client.send(proto.SignalMsg{Type: proto.MsgError, Code: "host_busy", Message: "设备正在被其他客户端控制"})
			return
		}
		oldHostSID = host.sessionID
		if oldSess, exists := h.sessions[oldHostSID]; exists && oldSess.client != nil {
			kickedClientID = oldSess.client.id
		}
		kickedClient, kickedDur, kickedHostID = h.cleanupSessionLocked(oldHostSID, host, "会话已被其他客户端接管")
		host.busy = false
		host.sessionID = ""
	}
	if client.sessionID != "" {
		prevSID = client.sessionID
		prevOther, prevDur, prevHostID = h.cleanupSessionLocked(prevSID, client, "切换到新会话")
	}

	sid := randID("s_")
	sess := &session{id: sid, host: host, client: client, startedAt: time.Now()}
	h.sessions[sid] = sess
	host.busy = true
	host.sessionID = sid
	client.sessionID = sid
	h.mu.Unlock()

	if kickedHostID != "" {
		h.cfg.Audit.Log(AuditEvent{
			Event:       "session_end",
			DeviceID:    kickedHostID,
			SessionID:   oldHostSID,
			DurationSec: kickedDur,
			Detail:      "taken_over",
		})
		h.cfg.Audit.Log(AuditEvent{
			Event:     "session_takeover",
			IP:        client.ip,
			Role:      client.role,
			DeviceID:  host.id,
			SessionID: sid,
			Detail:    fmt.Sprintf("old_session=%s kicked_client=%s", oldHostSID, kickedClientID),
		})
		if kickedClient != nil && kickedClient != client {
			_ = kickedClient.send(proto.SignalMsg{
				Type:      proto.MsgSessionStop,
				SessionID: oldHostSID,
				Message:   "当前会话已被其他客户端强制接管",
			})
		}
	}
	if prevHostID != "" {
		h.cfg.Audit.Log(AuditEvent{
			Event:       "session_end",
			DeviceID:    prevHostID,
			SessionID:   prevSID,
			DurationSec: prevDur,
			Detail:      "switched_session",
		})
		if prevOther != nil && prevOther != host {
			_ = prevOther.send(proto.SignalMsg{
				Type:      proto.MsgSessionStop,
				SessionID: prevSID,
				Message:   "切换到新会话",
			})
		}
	}

	detail := "codec=" + codec
	if purpose != "" {
		detail += " purpose=" + purpose
	}
	if force {
		detail += " force=true"
	}
	h.cfg.Audit.Log(AuditEvent{Event: "session_start", IP: client.ip, Role: client.role, DeviceID: host.id, SessionID: sid, Detail: detail})
	log.Printf("[signal] session started: %s client=%s -> host=%s codec=%q purpose=%q force=%v", sid, client.id, host.id, codec, purpose, force)
	_ = host.send(proto.SignalMsg{
		Type:       proto.MsgSessionStart,
		SessionID:  sid,
		TargetID:   client.id,
		Codec:      codec,
		Purpose:    purpose,
		ICEServers: h.buildICEServers(host.id),
	})
	h.broadcastDevices()
}

func (h *Hub) stopSession(sessionID string, sender *peer, reason string) {
	h.mu.Lock()
	if sessionID == "" && sender != nil {
		sessionID = sender.sessionID
	}
	if sessionID == "" {
		h.mu.Unlock()
		return
	}
	other, dur, hostID := h.cleanupSessionLocked(sessionID, sender, reason)
	h.mu.Unlock()

	if hostID != "" {
		h.cfg.Audit.Log(AuditEvent{Event: "session_end", DeviceID: hostID, SessionID: sessionID, DurationSec: dur, Detail: reason})
	}
	if other != nil {
		_ = other.send(proto.SignalMsg{
			Type:      proto.MsgSessionStop,
			SessionID: sessionID,
			Message:   reason,
		})
	}
	if hostID != "" {
		h.broadcastDevices()
	}
}

func (h *Hub) cleanupSessionLocked(sessionID string, sender *peer, _ string) (*peer, int64, string) {
	sess, ok := h.sessions[sessionID]
	if !ok {
		return nil, 0, ""
	}
	if sender != nil && sender != sess.host && sender != sess.client {
		return nil, 0, ""
	}
	delete(h.sessions, sessionID)
	dur := int64(time.Since(sess.startedAt).Seconds())
	hostID := sess.host.id
	sess.host.busy = false
	sess.host.sessionID = ""
	sess.client.sessionID = ""
	if sender == sess.host {
		return sess.client, dur, hostID
	}
	return sess.host, dur, hostID
}

func (h *Hub) relaySessionMsg(sender *peer, msg proto.SignalMsg) {
	h.mu.RLock()
	sess, ok := h.sessions[msg.SessionID]
	var dst *peer
	if ok {
		if sender == sess.host {
			dst = sess.client
		} else if sender == sess.client {
			dst = sess.host
		}
	}
	h.mu.RUnlock()

	if dst != nil {
		clean := proto.SignalMsg{
			Type:      msg.Type,
			SessionID: msg.SessionID,
			SDP:       msg.SDP,
			Candidate: msg.Candidate,
		}
		if msg.Type == proto.MsgOffer && sender == sess.host {
			clean.ICEServers = h.buildICEServers(dst.id)
		}
		_ = dst.send(clean)
	}
}

func (h *Hub) evictOldestOfflineKnownLocked() {
	onlineKeys := make(map[string]bool, len(h.hosts))
	for _, host := range h.hosts {
		onlineKeys[knownDeviceKey(host.macAddress, host.deviceName, host.id)] = true
	}
	var victimKey string
	var oldest int64
	for k, kd := range h.known {
		if onlineKeys[k] {
			continue
		}
		if victimKey == "" || kd.LastSeen < oldest {
			victimKey = k
			oldest = kd.LastSeen
		}
	}
	if victimKey != "" {
		delete(h.known, victimKey)
	}
}

func (h *Hub) removePeer(p *peer) {
	h.mu.Lock()
	if p.role == proto.RoleHost {
		delete(h.hosts, p.id)
		if p.deviceName != "" || p.macAddress != "" {
			key := knownDeviceKey(p.macAddress, p.deviceName, p.id)
			if kd, exists := h.known[key]; exists && kd.DeviceID == p.id {
				kd.LastSeen = time.Now().Unix()
				h.known[key] = kd
			}
		}
	} else {
		delete(h.clients, p.id)
	}
	var other *peer
	var dur int64
	var hostID string
	sid := p.sessionID
	if sid != "" {
		other, dur, hostID = h.cleanupSessionLocked(sid, p, "对端已离线")
	}
	h.mu.Unlock()

	if hostID != "" {
		h.cfg.Audit.Log(AuditEvent{Event: "session_end", DeviceID: hostID, SessionID: sid, DurationSec: dur, Detail: "peer_offline"})
	}
	if other != nil {
		_ = other.send(proto.SignalMsg{
			Type:      proto.MsgSessionStop,
			SessionID: sid,
			Message:   "对端已离线",
		})
	}
	log.Printf("[signal] %s disconnected: %s", p.role, p.id)
	if p.role == proto.RoleHost || sid != "" {
		h.broadcastDevices()
	}
}

func (h *Hub) exportKnownLocked() []KnownDevice {
	out := make([]KnownDevice, 0, len(h.known))
	for _, kd := range h.known {
		out = append(out, kd)
	}
	return out
}

func (h *Hub) snapshotDevices() []proto.DeviceInfo {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.snapshotDevicesLocked()
}

func (h *Hub) snapshotDevicesLocked() []proto.DeviceInfo {
	now := time.Now().Unix()
	list := make([]proto.DeviceInfo, 0, len(h.hosts)+len(h.known))
	onlineKeys := make(map[string]bool, len(h.hosts))
	for _, host := range h.hosts {
		if host.deviceName == "" && host.macAddress == "" {
			continue
		}
		key := knownDeviceKey(host.macAddress, host.deviceName, host.id)
		onlineKeys[key] = true
		kd := h.known[key]
		list = append(list, proto.DeviceInfo{
			DeviceID:      host.id,
			DeviceName:    host.deviceName,
			Note:          kd.Note,
			Group:         kd.Group,
			MACAddress:    host.macAddress,
			Width:         host.width,
			Height:        host.height,
			Encoder:       host.encoder,
			HEVCSupported: host.hevcSupported,
			Online:        true,
			LastSeen:      now,
			Busy:          host.busy,
		})
	}
	for key, kd := range h.known {
		if onlineKeys[key] {
			continue
		}
		list = append(list, proto.DeviceInfo{
			DeviceID:      kd.DeviceID,
			DeviceName:    kd.DeviceName,
			Note:          kd.Note,
			Group:         kd.Group,
			MACAddress:    kd.MACAddress,
			Width:         kd.Width,
			Height:        kd.Height,
			Encoder:       kd.Encoder,
			HEVCSupported: kd.HEVCSupported,
			Online:        false,
			LastSeen:      kd.LastSeen,
		})
	}
	sort.Slice(list, func(i, j int) bool {
		ni := strings.ToLower(list[i].DeviceName)
		nj := strings.ToLower(list[j].DeviceName)
		if ni != nj {
			return ni < nj
		}
		return list[i].DeviceID < list[j].DeviceID
	})
	return list
}

func (h *Hub) broadcastDevices() {
	h.mu.RLock()
	if len(h.clients) == 0 {
		h.mu.RUnlock()
		return
	}
	targets := make([]*peer, 0, len(h.clients))
	for _, c := range h.clients {
		targets = append(targets, c)
	}
	devices := h.snapshotDevicesLocked()
	seq := h.broadcastSeq.Add(1)
	h.mu.RUnlock()

	raw, err := json.Marshal(proto.SignalMsg{
		Type:    proto.MsgDeviceList,
		Devices: devices,
	})
	if err != nil {
		return
	}
	pm, err := websocket.NewPreparedMessage(websocket.TextMessage, raw)
	if err != nil {
		return
	}

	for _, c := range targets {
		go func(dst *peer) {
			_ = dst.sendPreparedSeq(seq, pm, broadcastWriteTimeout)
		}(c)
	}
}

// HostCount returns the number of currently connected hosts.
func (h *Hub) HostCount() int {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return len(h.hosts)
}

// ClearTURNIP clears the advertised TURN public IP (used when TURN reload rollback fails).
func (h *Hub) ClearTURNIP() {
	h.authMu.Lock()
	h.turnIP = ""
	h.authMu.Unlock()
}

// closeAllClientWS closes all authenticated client WebSocket connections.
func (h *Hub) closeAllClientWS() {
	h.mu.RLock()
	clients := make([]*peer, 0, len(h.clients))
	for _, c := range h.clients {
		clients = append(clients, c)
	}
	h.mu.RUnlock()
	for _, c := range clients {
		_ = c.conn.Close()
	}
}

// Wait blocks until all pending asynchronous device persistence goroutines complete.
func (h *Hub) Wait() {
	h.saveWG.Wait()
}

func (h *Hub) persistDevicesAsync() {
	if h.cfg.OnDevicesChange == nil {
		return
	}
	h.saveWG.Add(1)
	go func() {
		defer h.saveWG.Done()
		h.saveMu.Lock()
		defer h.saveMu.Unlock()
		h.mu.RLock()
		snapshot := h.exportKnownLocked()
		h.mu.RUnlock()
		h.cfg.OnDevicesChange(snapshot)
	}()
}

// UpdateDeviceMeta updates the persistent note and group for a known device and broadcasts updates.
func (h *Hub) UpdateDeviceMeta(deviceID, mac, name, note, group string) bool {
	cleanNote := sanitizeLabel(note, 64)
	cleanGroup := sanitizeLabel(group, 32)
	wantMAC := strings.ToUpper(strings.TrimSpace(mac))
	wantName := strings.TrimSpace(name)

	h.mu.Lock()
	targetKey := ""
	if deviceID != "" {
		for k, kd := range h.known {
			if kd.DeviceID == deviceID {
				targetKey = k
				break
			}
		}
	}
	if targetKey == "" && wantMAC != "" {
		k := "mac:" + wantMAC
		if _, ok := h.known[k]; ok {
			targetKey = k
		}
	}
	if targetKey == "" && wantName != "" {
		k := "name:" + wantName
		if _, ok := h.known[k]; ok {
			targetKey = k
		}
	}
	if targetKey == "" {
		h.mu.Unlock()
		return false
	}
	kd := h.known[targetKey]
	kd.Note = cleanNote
	kd.Group = cleanGroup
	h.known[targetKey] = kd
	h.mu.Unlock()

	h.persistDevicesAsync()
	h.broadcastDevices()
	return true
}

// DeleteOfflineDevice removes a remembered offline device by ID/MAC/name.
// Returns (deleted, isOnline).
func (h *Hub) DeleteOfflineDevice(deviceID, mac, name string) (bool, bool) {
	wantMAC := strings.ToUpper(strings.TrimSpace(mac))
	wantName := strings.TrimSpace(name)

	h.mu.Lock()
	onlineKeys := make(map[string]bool, len(h.hosts))
	for _, host := range h.hosts {
		onlineKeys[knownDeviceKey(host.macAddress, host.deviceName, host.id)] = true
	}
	targetKey := ""
	if deviceID != "" {
		for k, kd := range h.known {
			if kd.DeviceID == deviceID {
				targetKey = k
				break
			}
		}
	}
	if targetKey == "" && wantMAC != "" {
		k := "mac:" + wantMAC
		if _, ok := h.known[k]; ok {
			targetKey = k
		}
	}
	if targetKey == "" && wantName != "" {
		k := "name:" + wantName
		if _, ok := h.known[k]; ok {
			targetKey = k
		}
	}
	if targetKey == "" {
		h.mu.Unlock()
		return false, false
	}
	if onlineKeys[targetKey] {
		h.mu.Unlock()
		return false, true
	}
	delete(h.known, targetKey)
	h.mu.Unlock()

	h.persistDevicesAsync()
	h.broadcastDevices()
	return true, false
}
