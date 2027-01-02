package server

import (
	"io/fs"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"plumedesk/proto"
	"plumedesk/web"
)

func TestTURNCredentials(t *testing.T) {
	secret := "test-secret"
	user, cred := GenerateTURNCredentials(secret, "host_1", time.Minute)
	if _, ok := ValidateTURNCredential(secret, "plumedesk", user, cred); !ok {
		t.Fatalf("expected valid TURN credential")
	}
	if _, ok := ValidateTURNCredential("wrong", "plumedesk", user, cred); ok {
		t.Fatalf("expected wrong secret to fail")
	}
	expUser, expCred := GenerateTURNCredentials(secret, "host_1", -time.Second)
	if _, ok := ValidateTURNCredential(secret, "plumedesk", expUser, expCred); ok {
		t.Fatalf("expected expired credential to fail")
	}
}

func TestSignalingHubFlow(t *testing.T) {
	hub := NewHub(Config{
		Password:   "secret123",
		TURNIP:     "1.2.3.4",
		TURNPort:   3478,
		TURNSecret: "turnsec",
	})
	ts := httptest.NewServer(http.HandlerFunc(hub.ServeWS))
	defer ts.Close()
	wsURL := "ws" + strings.TrimPrefix(ts.URL, "http")

	// Wrong password rejected
	badConn, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
	if err != nil {
		t.Fatalf("dial bad: %v", err)
	}
	_ = badConn.WriteJSON(proto.SignalMsg{Type: proto.MsgAuth, Token: "nope", Role: proto.RoleClient})
	var badResp proto.SignalMsg
	if err := badConn.ReadJSON(&badResp); err != nil || badResp.Type != proto.MsgAuthErr {
		t.Fatalf("expected auth_err, got err=%v resp=%+v", err, badResp)
	}
	_ = badConn.Close()

	// Connect host
	hostConn, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
	if err != nil {
		t.Fatalf("dial host: %v", err)
	}
	defer hostConn.Close()
	_ = hostConn.WriteJSON(proto.SignalMsg{Type: proto.MsgAuth, Token: "secret123", Role: proto.RoleHost})
	var hostAuth proto.SignalMsg
	if err := hostConn.ReadJSON(&hostAuth); err != nil || hostAuth.Type != proto.MsgAuthOK {
		t.Fatalf("host auth failed: %v %+v", err, hostAuth)
	}
	if len(hostAuth.ICEServers) < 2 {
		t.Fatalf("expected STUN+TURN ice servers, got %+v", hostAuth.ICEServers)
	}
	_ = hostConn.WriteJSON(proto.SignalMsg{
		Type:          proto.MsgHostRegister,
		DeviceName:    "GamingPC",
		Width:         1920,
		Height:        1080,
		Encoder:       "NVENC",
		HEVCSupported: true,
	})

	// Connect client
	clientConn, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
	if err != nil {
		t.Fatalf("dial client: %v", err)
	}
	defer clientConn.Close()
	_ = clientConn.WriteJSON(proto.SignalMsg{Type: proto.MsgAuth, Token: "secret123", Role: proto.RoleClient})
	var clientAuth proto.SignalMsg
	if err := clientConn.ReadJSON(&clientAuth); err != nil || clientAuth.Type != proto.MsgAuthOK {
		t.Fatalf("client auth failed: %v %+v", err, clientAuth)
	}

	// Read device_list containing GamingPC
	var devList proto.SignalMsg
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if err := clientConn.ReadJSON(&devList); err != nil {
			t.Fatalf("read device list: %v", err)
		}
		if devList.Type == proto.MsgDeviceList && len(devList.Devices) == 1 && devList.Devices[0].DeviceName == "GamingPC" {
			break
		}
	}
	if len(devList.Devices) != 1 || devList.Devices[0].DeviceName != "GamingPC" || !devList.Devices[0].HEVCSupported || !devList.Devices[0].Online {
		t.Fatalf("unexpected device list: %+v", devList)
	}
	hostID := devList.Devices[0].DeviceID

	// Start session and relay offer/answer
	_ = clientConn.WriteJSON(proto.SignalMsg{Type: proto.MsgSessionStart, TargetID: hostID, Codec: proto.CodecH265})
	var startMsg proto.SignalMsg
	if err := hostConn.ReadJSON(&startMsg); err != nil || startMsg.Type != proto.MsgSessionStart {
		t.Fatalf("host expected session_start, got %v %+v", err, startMsg)
	}
	if startMsg.Codec != proto.CodecH265 {
		t.Fatalf("host expected codec %q, got %q", proto.CodecH265, startMsg.Codec)
	}
	_ = hostConn.WriteJSON(proto.SignalMsg{Type: proto.MsgOffer, SessionID: startMsg.SessionID, SDP: "v=0-offer"})

	var offerMsg proto.SignalMsg
	for {
		if err := clientConn.ReadJSON(&offerMsg); err != nil {
			t.Fatalf("client read offer: %v", err)
		}
		if offerMsg.Type == proto.MsgOffer {
			break
		}
	}
	if offerMsg.SDP != "v=0-offer" {
		t.Fatalf("unexpected offer sdp: %q", offerMsg.SDP)
	}
}

func TestHubSecurityTOTPAndRateLimit(t *testing.T) {
	hash, err := HashPassword("topsecret")
	if err != nil {
		t.Fatalf("HashPassword: %v", err)
	}
	totpSecret := "GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ"
	hub := NewHub(Config{
		PasswordHash: hash,
		TOTPSecret:   totpSecret,
		RateLimiter:  NewLoginRateLimiter(2, time.Minute),
		KnownDevices: []KnownDevice{
			{DeviceID: "off_1", DeviceName: "OfflinePC", MACAddress: "AA:BB:CC:DD:EE:FF", LastSeen: 1700000000},
		},
	})
	ts := httptest.NewServer(http.HandlerFunc(hub.ServeWS))
	defer ts.Close()
	wsURL := "ws" + strings.TrimPrefix(ts.URL, "http")

	// Wrong TOTP fails
	c1, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
	if err != nil {
		t.Fatalf("dial c1: %v", err)
	}
	_ = c1.WriteJSON(proto.SignalMsg{Type: proto.MsgAuth, Token: "topsecret", TOTP: "000000", Role: proto.RoleClient})
	var r1 proto.SignalMsg
	if err := c1.ReadJSON(&r1); err != nil || r1.Type != proto.MsgAuthErr {
		t.Fatalf("expected bad totp error, got err=%v resp=%+v", err, r1)
	}
	_ = c1.Close()

	// Second failure triggers ban
	c2, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
	if err != nil {
		t.Fatalf("dial c2: %v", err)
	}
	_ = c2.WriteJSON(proto.SignalMsg{Type: proto.MsgAuth, Token: "wrong", Role: proto.RoleClient})
	var r2 proto.SignalMsg
	if err := c2.ReadJSON(&r2); err != nil || r2.Type != proto.MsgAuthErr {
		t.Fatalf("expected auth error, got err=%v resp=%+v", err, r2)
	}
	_ = c2.Close()

	// Third attempt is blocked by rate limiter even with valid password+TOTP
	validCode, _ := ComputeTOTP(totpSecret, time.Now())
	c3, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
	if err != nil {
		t.Fatalf("dial c3: %v", err)
	}
	_ = c3.WriteJSON(proto.SignalMsg{Type: proto.MsgAuth, Token: "topsecret", TOTP: validCode, Role: proto.RoleClient})
	var r3 proto.SignalMsg
	if err := c3.ReadJSON(&r3); err != nil || r3.Type != proto.MsgAuthErr || !strings.Contains(r3.Message, "封禁") && !strings.Contains(r3.Message, "尝试次数") {
		t.Fatalf("expected rate-limit ban, got err=%v resp=%+v", err, r3)
	}
	_ = c3.Close()

	// Verify offline device is returned in snapshot
	devs := hub.snapshotDevices()
	if len(devs) != 1 || devs[0].Online || devs[0].MACAddress != "AA:BB:CC:DD:EE:FF" {
		t.Fatalf("expected offline remembered device, got %+v", devs)
	}
}

func TestEmbeddedWebAssets(t *testing.T) {
	sub, err := web.StaticFS()
	if err != nil {
		t.Fatalf("web.StaticFS failed: %v", err)
	}
	required := []string{
		"index.html",
		"manifest.json",
		"icon.svg",
		"sw.js",
		"assets",
	}
	for _, p := range required {
		if _, err := fs.Stat(sub, p); err != nil {
			t.Fatalf("embedded web asset missing: %s (%v)", p, err)
		}
	}
}

func TestHubCheckOriginCSWSH(t *testing.T) {
	hub := NewHub(Config{
		Password:       "pw",
		AllowedOrigins: []string{"https://trusted.example.com"},
	})
	ts := httptest.NewServer(http.HandlerFunc(hub.ServeWS))
	defer ts.Close()
	wsURL := "ws" + strings.TrimPrefix(ts.URL, "http")

	// Evil cross-origin rejected with 403
	hEvil := http.Header{"Origin": []string{"https://evil.example"}}
	if c, resp, err := websocket.DefaultDialer.Dial(wsURL, hEvil); err == nil {
		_ = c.Close()
		t.Fatalf("expected cross-origin websocket to be rejected")
	} else if resp == nil || resp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for cross-origin ws, got err=%v resp=%v", err, resp)
	}

	// Same-origin allowed
	hSame := http.Header{"Origin": []string{ts.URL}}
	cSame, _, err := websocket.DefaultDialer.Dial(wsURL, hSame)
	if err != nil {
		t.Fatalf("expected same-origin ws allowed, got %v", err)
	}
	_ = cSame.Close()

	// Allowlisted origin allowed
	hTrusted := http.Header{"Origin": []string{"https://trusted.example.com"}}
	cTrusted, _, err := websocket.DefaultDialer.Dial(wsURL, hTrusted)
	if err != nil {
		t.Fatalf("expected allowlisted origin ws allowed, got %v", err)
	}
	_ = cTrusted.Close()

	// Android LocalAssetServer loopback origin allowed
	hLoopback := http.Header{"Origin": []string{"http://127.0.0.1:18443"}}
	cLoopback, _, err := websocket.DefaultDialer.Dial(wsURL, hLoopback)
	if err != nil {
		t.Fatalf("expected loopback origin ws allowed, got %v", err)
	}
	_ = cLoopback.Close()

	// Wails PC client origin allowed
	hWails := http.Header{"Origin": []string{"http://wails.localhost"}}
	cWails, _, err := websocket.DefaultDialer.Dial(wsURL, hWails)
	if err != nil {
		t.Fatalf("expected wails origin ws allowed, got %v", err)
	}
	_ = cWails.Close()
}

func TestHubTOTPLockoutCannotBeResetByHostLoginAndReplayBlocked(t *testing.T) {
	totpSecret := "GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ"
	hub := NewHub(Config{
		Password:    "sharedpw",
		TOTPSecret:  totpSecret,
		RateLimiter: NewLoginRateLimiter(2, time.Minute),
	})
	ts := httptest.NewServer(http.HandlerFunc(hub.ServeWS))
	defer ts.Close()
	wsURL := "ws" + strings.TrimPrefix(ts.URL, "http")

	// 1. Client fails TOTP once
	c1, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
	if err != nil {
		t.Fatalf("dial c1: %v", err)
	}
	_ = c1.WriteJSON(proto.SignalMsg{Type: proto.MsgAuth, Token: "sharedpw", TOTP: "000000", Role: proto.RoleClient})
	var r1 proto.SignalMsg
	if err := c1.ReadJSON(&r1); err != nil || r1.Type != proto.MsgAuthErr {
		t.Fatalf("expected bad totp error, got err=%v resp=%+v", err, r1)
	}
	_ = c1.Close()

	// 2. Host logs in successfully from same IP (MUST NOT clear failure count)
	hConn, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
	if err != nil {
		t.Fatalf("dial host: %v", err)
	}
	_ = hConn.WriteJSON(proto.SignalMsg{Type: proto.MsgAuth, Token: "sharedpw", Role: proto.RoleHost})
	var hr proto.SignalMsg
	if err := hConn.ReadJSON(&hr); err != nil || hr.Type != proto.MsgAuthOK {
		t.Fatalf("expected host auth_ok, got err=%v resp=%+v", err, hr)
	}
	_ = hConn.Close()

	// 3. Client fails TOTP a second time -> MUST trigger ban
	c2, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
	if err != nil {
		t.Fatalf("dial c2: %v", err)
	}
	_ = c2.WriteJSON(proto.SignalMsg{Type: proto.MsgAuth, Token: "sharedpw", TOTP: "000001", Role: proto.RoleClient})
	var r2 proto.SignalMsg
	if err := c2.ReadJSON(&r2); err != nil || r2.Type != proto.MsgAuthErr || !strings.Contains(r2.Message, "封禁") {
		t.Fatalf("expected rate-limit ban after host login attempt, got err=%v resp=%+v", err, r2)
	}
	_ = c2.Close()

	// Replay protection on a fresh hub
	hub2 := NewHub(Config{
		Password:   "sharedpw",
		TOTPSecret: totpSecret,
	})
	ts2 := httptest.NewServer(http.HandlerFunc(hub2.ServeWS))
	defer ts2.Close()
	wsURL2 := "ws" + strings.TrimPrefix(ts2.URL, "http")

	validCode, _ := ComputeTOTP(totpSecret, time.Now())
	okConn, _, _ := websocket.DefaultDialer.Dial(wsURL2, nil)
	_ = okConn.WriteJSON(proto.SignalMsg{Type: proto.MsgAuth, Token: "sharedpw", TOTP: validCode, Role: proto.RoleClient})
	var okResp proto.SignalMsg
	if err := okConn.ReadJSON(&okResp); err != nil || okResp.Type != proto.MsgAuthOK {
		t.Fatalf("expected first valid totp login to succeed, got %v %+v", err, okResp)
	}
	_ = okConn.Close()

	replayConn, _, _ := websocket.DefaultDialer.Dial(wsURL2, nil)
	_ = replayConn.WriteJSON(proto.SignalMsg{Type: proto.MsgAuth, Token: "sharedpw", TOTP: validCode, Role: proto.RoleClient})
	var replayResp proto.SignalMsg
	if err := replayConn.ReadJSON(&replayResp); err != nil || replayResp.Type != proto.MsgAuthErr {
		t.Fatalf("expected replayed totp login to fail, got %v %+v", err, replayResp)
	}
	_ = replayConn.Close()
}

func TestHubHostTokenSeparationAndSessionStopAuthz(t *testing.T) {
	hub := NewHub(Config{
		Password:  "client-pw",
		HostToken: "host-only-token",
	})
	ts := httptest.NewServer(http.HandlerFunc(hub.ServeWS))
	defer ts.Close()
	wsURL := "ws" + strings.TrimPrefix(ts.URL, "http")

	// Host using client password must be rejected
	badHost, _, _ := websocket.DefaultDialer.Dial(wsURL, nil)
	_ = badHost.WriteJSON(proto.SignalMsg{Type: proto.MsgAuth, Token: "client-pw", Role: proto.RoleHost})
	var badResp proto.SignalMsg
	if err := badHost.ReadJSON(&badResp); err != nil || badResp.Type != proto.MsgAuthErr {
		t.Fatalf("expected host with client pw rejected, got %v %+v", err, badResp)
	}
	_ = badHost.Close()

	// Host using HostToken succeeds
	hostConn, _, _ := websocket.DefaultDialer.Dial(wsURL, nil)
	defer hostConn.Close()
	_ = hostConn.WriteJSON(proto.SignalMsg{Type: proto.MsgAuth, Token: "host-only-token", Role: proto.RoleHost})
	var hAuth proto.SignalMsg
	if err := hostConn.ReadJSON(&hAuth); err != nil || hAuth.Type != proto.MsgAuthOK {
		t.Fatalf("expected host with host token accepted, got %v %+v", err, hAuth)
	}
	_ = hostConn.WriteJSON(proto.SignalMsg{Type: proto.MsgHostRegister, DeviceName: "PC1", MACAddress: "aa-bb-cc-dd-ee-ff"})

	// Client A connects and starts session
	cA, _, _ := websocket.DefaultDialer.Dial(wsURL, nil)
	defer cA.Close()
	_ = cA.WriteJSON(proto.SignalMsg{Type: proto.MsgAuth, Token: "client-pw", Role: proto.RoleClient})
	var aAuth proto.SignalMsg
	_ = cA.ReadJSON(&aAuth)

	var dl proto.SignalMsg
	for {
		_ = cA.ReadJSON(&dl)
		if dl.Type == proto.MsgDeviceList && len(dl.Devices) == 1 {
			break
		}
	}
	_ = cA.WriteJSON(proto.SignalMsg{Type: proto.MsgSessionStart, TargetID: dl.Devices[0].DeviceID})
	var startMsg proto.SignalMsg
	if err := hostConn.ReadJSON(&startMsg); err != nil || startMsg.Type != proto.MsgSessionStart {
		t.Fatalf("expected session_start, got %v %+v", err, startMsg)
	}

	// Client B attempts unauthorized stop of Client A's session
	cB, _, _ := websocket.DefaultDialer.Dial(wsURL, nil)
	defer cB.Close()
	_ = cB.WriteJSON(proto.SignalMsg{Type: proto.MsgAuth, Token: "client-pw", Role: proto.RoleClient})
	var bAuth proto.SignalMsg
	_ = cB.ReadJSON(&bAuth)
	_ = cB.WriteJSON(proto.SignalMsg{Type: proto.MsgSessionStop, SessionID: startMsg.SessionID})
	_ = cB.WriteJSON(proto.SignalMsg{Type: proto.MsgPing})
	var pong proto.SignalMsg
	for {
		if err := cB.ReadJSON(&pong); err != nil {
			t.Fatalf("read pong: %v", err)
		}
		if pong.Type == proto.MsgPong {
			break
		}
	}

	hub.mu.RLock()
	_, stillActive := hub.sessions[startMsg.SessionID]
	hub.mu.RUnlock()
	if !stillActive {
		t.Fatalf("expected unauthorized MsgSessionStop not to tear down active session")
	}
}

func TestTURNPermissionHandlerBlocksSSRF(t *testing.T) {
	pubRelay := net.ParseIP("203.0.113.10")
	blocked := []string{
		"127.0.0.1",
		"::1",
		"::ffff:127.0.0.1",
		"0.0.0.0",
		"169.254.169.254",
		"::ffff:169.254.169.254",
		"10.0.0.1",
		"172.16.5.4",
		"192.168.1.1",
		"100.64.0.1",
		"198.18.0.1",
		"255.255.255.255",
	}
	for _, s := range blocked {
		ip := net.ParseIP(s)
		if IsAllowedTURNPeerIP(pubRelay, ip) {
			t.Fatalf("expected peer IP %s to be blocked for public relay", s)
		}
	}
	if !IsAllowedTURNPeerIP(pubRelay, net.ParseIP("203.0.113.10")) {
		t.Fatalf("expected relay self IP to be allowed at permission layer for relay-to-relay")
	}
	if !IsAllowedTURNPeerIP(pubRelay, net.ParseIP("::ffff:203.0.113.10")) {
		t.Fatalf("expected IPv4-mapped relay self IP to be allowed at permission layer")
	}
	if !IsAllowedTURNPeerIP(pubRelay, net.ParseIP("198.51.100.42")) {
		t.Fatalf("expected normal public peer IP to be allowed")
	}
}

func TestResolveClientIP(t *testing.T) {
	trusted, err := ParseTrustedProxies([]string{"127.0.0.1", "10.0.0.0/8"})
	if err != nil {
		t.Fatalf("ParseTrustedProxies: %v", err)
	}

	// Trusted proxy with X-Real-IP
	req1 := httptest.NewRequest(http.MethodGet, "/ws", nil)
	req1.RemoteAddr = "127.0.0.1:54321"
	req1.Header.Set("X-Real-IP", "198.51.100.25")
	req1.Header.Set("X-Forwarded-For", "203.0.113.9, 10.1.2.3")
	if got := resolveClientIP(req1, trusted); got != "198.51.100.25" {
		t.Fatalf("expected X-Real-IP from trusted proxy, got %q", got)
	}

	// Trusted proxy without X-Real-IP picks rightmost non-trusted X-Forwarded-For IP
	req2 := httptest.NewRequest(http.MethodGet, "/ws", nil)
	req2.RemoteAddr = "127.0.0.1:54321"
	req2.Header.Set("X-Forwarded-For", "203.0.113.1, 198.51.100.88, 10.2.3.4")
	if got := resolveClientIP(req2, trusted); got != "198.51.100.88" {
		t.Fatalf("expected rightmost untrusted XFF IP, got %q", got)
	}

	// Untrusted source spoofing headers must be ignored
	req3 := httptest.NewRequest(http.MethodGet, "/ws", nil)
	req3.RemoteAddr = "203.0.113.77:12345"
	req3.Header.Set("X-Real-IP", "198.51.100.25")
	req3.Header.Set("X-Forwarded-For", "198.51.100.99")
	if got := resolveClientIP(req3, trusted); got != "203.0.113.77" {
		t.Fatalf("expected spoofed headers from untrusted source to be ignored, got %q", got)
	}

	// Empty trusted list must ignore headers even from loopback
	req4 := httptest.NewRequest(http.MethodGet, "/ws", nil)
	req4.RemoteAddr = "127.0.0.1:54321"
	req4.Header.Set("X-Real-IP", "198.51.100.25")
	if got := resolveClientIP(req4, nil); got != "127.0.0.1" {
		t.Fatalf("expected headers ignored when no trusted proxy configured, got %q", got)
	}

	// Malformed rightmost XFF entry stops traversal and falls back to RemoteAddr
	req5 := httptest.NewRequest(http.MethodGet, "/ws", nil)
	req5.RemoteAddr = "127.0.0.1:54321"
	req5.Header.Set("X-Forwarded-For", "198.51.100.25, not-an-ip")
	if got := resolveClientIP(req5, trusted); got != "127.0.0.1" {
		t.Fatalf("expected malformed XFF to fall back to remote addr, got %q", got)
	}

	// Rate limiter behind trusted reverse proxy isolates clients by real IP
	hub := NewHub(Config{
		Password:        "pw",
		TrustedProxyIPs: []string{"127.0.0.1"},
		RateLimiter:     NewLoginRateLimiter(1, time.Minute),
	})
	ts := httptest.NewServer(http.HandlerFunc(hub.ServeWS))
	defer ts.Close()
	wsURL := "ws" + strings.TrimPrefix(ts.URL, "http")

	cFail, _, err := websocket.DefaultDialer.Dial(wsURL, http.Header{"X-Real-IP": []string{"198.51.100.10"}})
	if err != nil {
		t.Fatalf("dial fail client: %v", err)
	}
	_ = cFail.WriteJSON(proto.SignalMsg{Type: proto.MsgAuth, Token: "bad", Role: proto.RoleClient})
	var failResp proto.SignalMsg
	_ = cFail.ReadJSON(&failResp)
	_ = cFail.Close()

	// Different real IP through the same loopback proxy must NOT be banned
	cGood, _, err := websocket.DefaultDialer.Dial(wsURL, http.Header{"X-Real-IP": []string{"198.51.100.11"}})
	if err != nil {
		t.Fatalf("dial good client: %v", err)
	}
	defer cGood.Close()
	_ = cGood.WriteJSON(proto.SignalMsg{Type: proto.MsgAuth, Token: "pw", Role: proto.RoleClient})
	var goodResp proto.SignalMsg
	if err := cGood.ReadJSON(&goodResp); err != nil || goodResp.Type != proto.MsgAuthOK {
		t.Fatalf("expected second real IP not to be locked out, got err=%v resp=%+v", err, goodResp)
	}
}

func TestHubSessionForceTakeover(t *testing.T) {
	auditPath := filepath.Join(t.TempDir(), "audit.jsonl")
	audit, err := NewAuditLogger(auditPath)
	if err != nil {
		t.Fatalf("NewAuditLogger: %v", err)
	}
	defer audit.Close()

	hub := NewHub(Config{
		Password: "pw",
		Audit:    audit,
	})
	ts := httptest.NewServer(http.HandlerFunc(hub.ServeWS))
	defer ts.Close()
	wsURL := "ws" + strings.TrimPrefix(ts.URL, "http")

	// Host connects & registers
	hostConn, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
	if err != nil {
		t.Fatalf("dial host: %v", err)
	}
	defer hostConn.Close()
	_ = hostConn.WriteJSON(proto.SignalMsg{Type: proto.MsgAuth, Token: "pw", Role: proto.RoleHost})
	var hAuth proto.SignalMsg
	if err := hostConn.ReadJSON(&hAuth); err != nil || hAuth.Type != proto.MsgAuthOK {
		t.Fatalf("host auth failed: %v %+v", err, hAuth)
	}
	_ = hostConn.WriteJSON(proto.SignalMsg{Type: proto.MsgHostRegister, DeviceName: "Workstation", Width: 1920, Height: 1080})

	// Client A connects
	cA, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
	if err != nil {
		t.Fatalf("dial client A: %v", err)
	}
	defer cA.Close()
	_ = cA.WriteJSON(proto.SignalMsg{Type: proto.MsgAuth, Token: "pw", Role: proto.RoleClient})
	var aAuth proto.SignalMsg
	_ = cA.ReadJSON(&aAuth)

	var dl proto.SignalMsg
	for {
		if err := cA.ReadJSON(&dl); err != nil {
			t.Fatalf("cA read device list: %v", err)
		}
		if dl.Type == proto.MsgDeviceList && len(dl.Devices) == 1 {
			break
		}
	}
	hostID := dl.Devices[0].DeviceID

	// Client A starts session 1
	_ = cA.WriteJSON(proto.SignalMsg{Type: proto.MsgSessionStart, TargetID: hostID})
	var start1 proto.SignalMsg
	if err := hostConn.ReadJSON(&start1); err != nil || start1.Type != proto.MsgSessionStart {
		t.Fatalf("host expected first session_start, got %v %+v", err, start1)
	}

	// Client B connects
	cB, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
	if err != nil {
		t.Fatalf("dial client B: %v", err)
	}
	defer cB.Close()
	_ = cB.WriteJSON(proto.SignalMsg{Type: proto.MsgAuth, Token: "pw", Role: proto.RoleClient})
	var bAuth proto.SignalMsg
	_ = cB.ReadJSON(&bAuth)

	// Without force, Client B is rejected with host_busy
	_ = cB.WriteJSON(proto.SignalMsg{Type: proto.MsgSessionStart, TargetID: hostID})
	var errMsg proto.SignalMsg
	for {
		if err := cB.ReadJSON(&errMsg); err != nil {
			t.Fatalf("cB read busy error: %v", err)
		}
		if errMsg.Type == proto.MsgError {
			break
		}
	}
	if errMsg.Code != "host_busy" || !strings.Contains(errMsg.Message, "控制") {
		t.Fatalf("expected host_busy error, got %+v", errMsg)
	}

	// With force: true, Client B takes over the session
	_ = cB.WriteJSON(proto.SignalMsg{Type: proto.MsgSessionStart, TargetID: hostID, Force: true, Codec: proto.CodecH264})

	// Host receives new session_start with a different SessionID
	var start2 proto.SignalMsg
	if err := hostConn.ReadJSON(&start2); err != nil || start2.Type != proto.MsgSessionStart {
		t.Fatalf("host expected second session_start, got %v %+v", err, start2)
	}
	if start2.SessionID == start1.SessionID || start2.TargetID != bAuth.DeviceID {
		t.Fatalf("unexpected takeover session_start: %+v (old=%s clientB=%s)", start2, start1.SessionID, bAuth.DeviceID)
	}

	// Client A receives session_stop for old session
	var stopA proto.SignalMsg
	for {
		if err := cA.ReadJSON(&stopA); err != nil {
			t.Fatalf("cA read session_stop: %v", err)
		}
		if stopA.Type == proto.MsgSessionStop {
			break
		}
	}
	if stopA.SessionID != start1.SessionID {
		t.Fatalf("expected stop for old session %s, got %+v", start1.SessionID, stopA)
	}

	// Verify old session removed and only new session active
	hub.mu.RLock()
	_, oldExists := hub.sessions[start1.SessionID]
	_, newExists := hub.sessions[start2.SessionID]
	hub.mu.RUnlock()
	if oldExists || !newExists {
		t.Fatalf("unexpected sessions state: oldExists=%v newExists=%v", oldExists, newExists)
	}

	// Verify audit log recorded session_takeover
	auditData, err := os.ReadFile(auditPath)
	if err != nil {
		t.Fatalf("read audit log: %v", err)
	}
	if !strings.Contains(string(auditData), `"event":"session_takeover"`) {
		t.Fatalf("expected session_takeover audit entry, got:\n%s", string(auditData))
	}
}

func TestSecurityHeadersMiddleware(t *testing.T) {
	h := SecurityHeadersMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("ok"))
	}))
	rr := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	h.ServeHTTP(rr, req)

	if got := rr.Header().Get("Content-Security-Policy"); !strings.Contains(got, "script-src 'self'") {
		t.Fatalf("missing/weak CSP header: %q", got)
	}
	if got := rr.Header().Get("X-Frame-Options"); got != "DENY" {
		t.Fatalf("expected X-Frame-Options DENY, got %q", got)
	}
	if got := rr.Header().Get("X-Content-Type-Options"); got != "nosniff" {
		t.Fatalf("expected X-Content-Type-Options nosniff, got %q", got)
	}
}

func TestDeviceListRefreshAndMACHostDeduplication(t *testing.T) {
	hub := NewHub(Config{Password: "secret123"})
	ts := httptest.NewServer(http.HandlerFunc(hub.ServeWS))
	defer ts.Close()
	wsURL := "ws" + strings.TrimPrefix(ts.URL, "http")

	dialAndAuth := func(role string) (*websocket.Conn, proto.SignalMsg) {
		c, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
		if err != nil {
			t.Fatalf("dial %s: %v", role, err)
		}
		if err := c.WriteJSON(proto.SignalMsg{Type: proto.MsgAuth, Token: "secret123", Role: role}); err != nil {
			t.Fatalf("auth write %s: %v", role, err)
		}
		var resp proto.SignalMsg
		if err := c.ReadJSON(&resp); err != nil || resp.Type != proto.MsgAuthOK {
			t.Fatalf("auth %s failed: err=%v resp=%+v", role, err, resp)
		}
		return c, resp
	}

	clientConn, _ := dialAndAuth(proto.RoleClient)
	defer clientConn.Close()
	// Drain initial empty device_list
	var initList proto.SignalMsg
	if err := clientConn.ReadJSON(&initList); err != nil || initList.Type != proto.MsgDeviceList {
		t.Fatalf("expected initial device_list, got err=%v msg=%+v", err, initList)
	}

	// Register first host with MAC
	host1, auth1 := dialAndAuth(proto.RoleHost)
	defer host1.Close()
	_ = host1.WriteJSON(proto.SignalMsg{
		Type:       proto.MsgHostRegister,
		DeviceName: "DeskPC",
		MACAddress: "AA:BB:CC:DD:EE:FF",
		Width:      1920,
		Height:     1080,
	})
	var list1 proto.SignalMsg
	if err := clientConn.ReadJSON(&list1); err != nil || list1.Type != proto.MsgDeviceList || len(list1.Devices) != 1 {
		t.Fatalf("expected 1 device after host1 register, got err=%v msg=%+v", err, list1)
	}

	// Register second host with the SAME MAC -> should evict host1
	host2, auth2 := dialAndAuth(proto.RoleHost)
	defer host2.Close()
	_ = host2.WriteJSON(proto.SignalMsg{
		Type:       proto.MsgHostRegister,
		DeviceName: "DeskPC",
		MACAddress: "aa:bb:cc:dd:ee:ff",
		Width:      2560,
		Height:     1440,
	})
	deadline := time.Now().Add(2 * time.Second)
	var latest proto.SignalMsg
	for time.Now().Before(deadline) {
		_ = clientConn.SetReadDeadline(time.Now().Add(500 * time.Millisecond))
		if err := clientConn.ReadJSON(&latest); err != nil {
			continue
		}
		if latest.Type == proto.MsgDeviceList && len(latest.Devices) == 1 && latest.Devices[0].DeviceID == auth2.DeviceID {
			break
		}
	}
	_ = clientConn.SetReadDeadline(time.Time{})
	if len(latest.Devices) != 1 || latest.Devices[0].DeviceID != auth2.DeviceID || latest.Devices[0].Width != 2560 {
		t.Fatalf("expected host1(%s) evicted by host2(%s), got %+v", auth1.DeviceID, auth2.DeviceID, latest.Devices)
	}
	if got := hub.HostCount(); got != 1 {
		t.Fatalf("expected HostCount=1 after dedup, got %d", got)
	}

	// Explicit client MsgDeviceList refresh request
	if err := clientConn.WriteJSON(proto.SignalMsg{Type: proto.MsgDeviceList}); err != nil {
		t.Fatalf("send device_list refresh: %v", err)
	}
	var refreshed proto.SignalMsg
	_ = clientConn.SetReadDeadline(time.Now().Add(2 * time.Second))
	if err := clientConn.ReadJSON(&refreshed); err != nil || refreshed.Type != proto.MsgDeviceList {
		t.Fatalf("expected device_list reply, got err=%v msg=%+v", err, refreshed)
	}
	if len(refreshed.Devices) != 1 || !refreshed.Devices[0].Online || refreshed.Devices[0].DeviceID != auth2.DeviceID {
		t.Fatalf("unexpected refreshed devices: %+v", refreshed.Devices)
	}
}

func TestBroadcastDevicesPreparedAndNonBlocking(t *testing.T) {
	hub := NewHub(Config{Password: "secret123"})
	ts := httptest.NewServer(http.HandlerFunc(hub.ServeWS))
	defer ts.Close()
	wsURL := "ws" + strings.TrimPrefix(ts.URL, "http")

	dialClient := func() *websocket.Conn {
		c, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
		if err != nil {
			t.Fatalf("dial client: %v", err)
		}
		_ = c.WriteJSON(proto.SignalMsg{Type: proto.MsgAuth, Token: "secret123", Role: proto.RoleClient})
		var okMsg proto.SignalMsg
		if err := c.ReadJSON(&okMsg); err != nil || okMsg.Type != proto.MsgAuthOK {
			t.Fatalf("client auth failed: err=%v msg=%+v", err, okMsg)
		}
		// Drain initial device_list.
		var initList proto.SignalMsg
		if err := c.ReadJSON(&initList); err != nil || initList.Type != proto.MsgDeviceList {
			t.Fatalf("expected initial device_list, got err=%v msg=%+v", err, initList)
		}
		return c
	}

	c1 := dialClient()
	defer c1.Close()

	// Grab c1's server-side peer before connecting c2 so we know which socket is blocked.
	hub.mu.RLock()
	var blocked *peer
	for _, p := range hub.clients {
		blocked = p
		break
	}
	hub.mu.RUnlock()
	if blocked == nil {
		t.Fatalf("expected connected client peer for c1")
	}

	c2 := dialClient()
	defer c2.Close()

	// Simulate a slow/blocked peer holding writeMu while broadcastDevices runs.
	blocked.writeMu.Lock()
	released := false
	defer func() {
		if !released {
			blocked.writeMu.Unlock()
		}
	}()

	// Register a host; broadcastDevices must return immediately and deliver to c2.
	hostConn, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
	if err != nil {
		t.Fatalf("dial host: %v", err)
	}
	defer hostConn.Close()
	_ = hostConn.WriteJSON(proto.SignalMsg{Type: proto.MsgAuth, Token: "secret123", Role: proto.RoleHost})
	var hAuth proto.SignalMsg
	if err := hostConn.ReadJSON(&hAuth); err != nil || hAuth.Type != proto.MsgAuthOK {
		t.Fatalf("host auth failed: err=%v msg=%+v", err, hAuth)
	}
	_ = hostConn.WriteJSON(proto.SignalMsg{
		Type:       proto.MsgHostRegister,
		DeviceName: "FastPC",
		Width:      1920,
		Height:     1080,
	})

	_ = c2.SetReadDeadline(time.Now().Add(time.Second))
	var got proto.SignalMsg
	if err := c2.ReadJSON(&got); err != nil {
		t.Fatalf("unblocked client should receive broadcast despite slow peer: %v", err)
	}
	if got.Type != proto.MsgDeviceList || len(got.Devices) != 1 || got.Devices[0].DeviceName != "FastPC" {
		t.Fatalf("unexpected broadcast payload: %+v", got)
	}

	// Verify sendPreparedSeq drops stale sequence numbers without writing to the socket.
	blocked.writeMu.Unlock()
	released = true
	stalePM, err := websocket.NewPreparedMessage(websocket.TextMessage, []byte(`{"type":"device_list","devices":[]}`))
	if err != nil {
		t.Fatalf("NewPreparedMessage: %v", err)
	}
	blocked.writeMu.Lock()
	blocked.lastBroadcastSeq = 100
	blocked.writeMu.Unlock()
	if err := blocked.sendPreparedSeq(50, stalePM, time.Second); err != nil {
		t.Fatalf("expected stale sendPreparedSeq to return nil, got %v", err)
	}
	blocked.writeMu.Lock()
	if blocked.lastBroadcastSeq != 100 {
		blocked.writeMu.Unlock()
		t.Fatalf("expected lastBroadcastSeq to stay 100, got %d", blocked.lastBroadcastSeq)
	}
	blocked.writeMu.Unlock()
}

func TestStopSessionConcurrentRace(t *testing.T) {
	hub := NewHub(Config{Password: "secret123"})
	ts := httptest.NewServer(http.HandlerFunc(hub.ServeWS))
	defer ts.Close()
	wsURL := "ws" + strings.TrimPrefix(ts.URL, "http")

	hostConn, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
	if err != nil {
		t.Fatalf("dial host: %v", err)
	}
	defer hostConn.Close()
	_ = hostConn.WriteJSON(proto.SignalMsg{Type: proto.MsgAuth, Token: "secret123", Role: proto.RoleHost})
	var hAuth proto.SignalMsg
	if err := hostConn.ReadJSON(&hAuth); err != nil || hAuth.Type != proto.MsgAuthOK {
		t.Fatalf("host auth failed: err=%v msg=%+v", err, hAuth)
	}
	_ = hostConn.WriteJSON(proto.SignalMsg{Type: proto.MsgHostRegister, DeviceName: "RaceHost", Width: 1280, Height: 720})

	clientConn, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
	if err != nil {
		t.Fatalf("dial client: %v", err)
	}
	defer clientConn.Close()
	_ = clientConn.WriteJSON(proto.SignalMsg{Type: proto.MsgAuth, Token: "secret123", Role: proto.RoleClient})
	var cAuth proto.SignalMsg
	if err := clientConn.ReadJSON(&cAuth); err != nil || cAuth.Type != proto.MsgAuthOK {
		t.Fatalf("client auth failed: err=%v msg=%+v", err, cAuth)
	}

	// Wait until host registration is complete.
	var hostID string
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		devs := hub.snapshotDevices()
		if len(devs) == 1 && devs[0].DeviceName == "RaceHost" {
			hostID = devs[0].DeviceID
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if hostID == "" {
		t.Fatalf("host did not register in time")
	}

	hub.mu.RLock()
	hostPeer := hub.hosts[hostID]
	clientPeer := hub.clients[cAuth.DeviceID]
	hub.mu.RUnlock()

	for iter := 0; iter < 50; iter++ {
		hub.startSession(clientPeer, hostID, proto.CodecH264, "", true)
		var wg sync.WaitGroup
		wg.Add(3)
		go func() {
			defer wg.Done()
			hub.stopSession("", clientPeer, "client_stop")
		}()
		go func() {
			defer wg.Done()
			hub.stopSession("", hostPeer, "host_stop")
		}()
		go func() {
			defer wg.Done()
			hub.stopSession("", clientPeer, "client_stop_2")
		}()
		wg.Wait()
	}
}
