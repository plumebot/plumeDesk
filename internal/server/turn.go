package server

import (
	"crypto/hmac"
	"crypto/sha1"
	"encoding/base64"
	"errors"
	"fmt"
	"log"
	"net"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pion/turn/v4"
)

const (
	// DefaultTURNMinPort is the default inclusive lower bound for TURN UDP relay allocations.
	DefaultTURNMinPort = 49160
	// DefaultTURNMaxPort is the default inclusive upper bound for TURN UDP relay allocations.
	DefaultTURNMaxPort = 49259
	// turnUDPSocketBufferBytes enlarges TURN UDP kernel socket buffers for high-bitrate bursts.
	turnUDPSocketBufferBytes = 4 * 1024 * 1024
)

func tuneUDPPacketConn(pc net.PacketConn, bufBytes int) {
	if pc == nil || bufBytes <= 0 {
		return
	}
	if s, ok := pc.(interface {
		SetReadBuffer(int) error
		SetWriteBuffer(int) error
	}); ok {
		_ = s.SetReadBuffer(bufBytes)
		_ = s.SetWriteBuffer(bufBytes)
	}
}

// ErrTURNRelayPeerPortBlocked is returned when a relay allocation tries to send
// to the relay's own IP on a port that is not an active local TURN allocation.
var ErrTURNRelayPeerPortBlocked = errors.New("turn relay peer port is not an active allocation")

// ErrTURNReloadRollbackFailed is returned when starting a new TURN public IP fails
// and restarting the previous public IP also fails (the server leaves TURN disabled).
var ErrTURNReloadRollbackFailed = errors.New("turn reload failed and rollback failed")

// ValidateTURNPortRange ensures 0 < minPort <= maxPort <= 65535.
func ValidateTURNPortRange(minPort, maxPort int) error {
	if minPort <= 0 || maxPort <= 0 || minPort > maxPort || maxPort > 65535 {
		return fmt.Errorf("invalid turn port range: min=%d max=%d (require 0 < min <= max <= 65535)", minPort, maxPort)
	}
	return nil
}

type relayPortEntry struct {
	relayAddr    *net.UDPAddr
	loopbackAddr *net.UDPAddr
}

// relayPortRegistry tracks currently active local TURN UDP relay ports
// using a fixed-length atomic pointer table for lock-free O(1) RTP lookup.
type relayPortRegistry struct {
	relayIP    net.IP
	loopbackIP net.IP
	ports      []atomic.Pointer[relayPortEntry]
}

func newRelayPortRegistry(relayIP net.IP) *relayPortRegistry {
	ipCopy := make(net.IP, len(relayIP))
	copy(ipCopy, relayIP)
	loopbackIP := net.IPv4(127, 0, 0, 1)
	if ipCopy.To4() == nil {
		loopbackIP = net.IPv6loopback
	}
	return &relayPortRegistry{
		relayIP:    ipCopy,
		loopbackIP: loopbackIP,
		ports:      make([]atomic.Pointer[relayPortEntry], 65536),
	}
}

func (r *relayPortRegistry) Add(port int) {
	if r == nil || port <= 0 || port > 65535 {
		return
	}
	entry := &relayPortEntry{
		relayAddr: &net.UDPAddr{
			IP:   r.relayIP,
			Port: port,
		},
		loopbackAddr: &net.UDPAddr{
			IP:   r.loopbackIP,
			Port: port,
		},
	}
	r.ports[port].Store(entry)
}

func (r *relayPortRegistry) Remove(port int) {
	if r == nil || port <= 0 || port > 65535 {
		return
	}
	r.ports[port].Store(nil)
}

func (r *relayPortRegistry) Lookup(port int) (*relayPortEntry, bool) {
	if r == nil || port <= 0 || port > 65535 {
		return nil, false
	}
	entry := r.ports[port].Load()
	return entry, entry != nil
}

func (r *relayPortRegistry) Has(port int) bool {
	_, ok := r.Lookup(port)
	return ok
}

type scopedRelayPacketConn struct {
	net.PacketConn
	relayIP   net.IP
	port      int
	registry  *relayPortRegistry
	closeOnce sync.Once
}

func normalizeIP(ip net.IP) net.IP {
	if ip == nil {
		return nil
	}
	if v4 := ip.To4(); v4 != nil {
		return v4
	}
	return ip
}

func (c *scopedRelayPacketConn) WriteTo(p []byte, addr net.Addr) (int, error) {
	if udpAddr, ok := addr.(*net.UDPAddr); ok && udpAddr != nil {
		dstIP := normalizeIP(udpAddr.IP)
		if c.relayIP != nil && dstIP != nil && dstIP.Equal(c.relayIP) {
			entry, active := c.registry.Lookup(udpAddr.Port)
			if !active {
				return 0, ErrTURNRelayPeerPortBlocked
			}
			if udpAddr.Zone == "" {
				addr = entry.loopbackAddr
			} else {
				addr = &net.UDPAddr{
					IP:   entry.loopbackAddr.IP,
					Port: udpAddr.Port,
					Zone: udpAddr.Zone,
				}
			}
		}
	}
	return c.PacketConn.WriteTo(p, addr)
}

func (c *scopedRelayPacketConn) ReadFrom(p []byte) (int, net.Addr, error) {
	n, addr, err := c.PacketConn.ReadFrom(p)
	if err == nil && c.relayIP != nil {
		if udpAddr, ok := addr.(*net.UDPAddr); ok && udpAddr != nil {
			srcIP := normalizeIP(udpAddr.IP)
			if srcIP != nil && srcIP.IsLoopback() {
				if entry, active := c.registry.Lookup(udpAddr.Port); active {
					addr = entry.relayAddr
				}
			}
		}
	}
	return n, addr, err
}

func (c *scopedRelayPacketConn) Close() error {
	c.closeOnce.Do(func() {
		c.registry.Remove(c.port)
	})
	return c.PacketConn.Close()
}

type scopedRelayGenerator struct {
	inner    *turn.RelayAddressGeneratorPortRange
	relayIP  net.IP
	registry *relayPortRegistry
}

func newScopedRelayGenerator(relayIP net.IP, minPort, maxPort uint16) *scopedRelayGenerator {
	normIP := normalizeIP(relayIP)
	ipCopy := make(net.IP, len(normIP))
	copy(ipCopy, normIP)
	return &scopedRelayGenerator{
		inner: &turn.RelayAddressGeneratorPortRange{
			RelayAddress: ipCopy,
			Address:      "0.0.0.0",
			MinPort:      minPort,
			MaxPort:      maxPort,
		},
		relayIP:  ipCopy,
		registry: newRelayPortRegistry(ipCopy),
	}
}

func (g *scopedRelayGenerator) Validate() error {
	return g.inner.Validate()
}

func (g *scopedRelayGenerator) AllocatePacketConn(network string, requestedPort int) (net.PacketConn, net.Addr, error) {
	conn, relayAddr, err := g.inner.AllocatePacketConn(network, requestedPort)
	if err != nil {
		return nil, nil, err
	}
	tuneUDPPacketConn(conn, turnUDPSocketBufferBytes)
	port := 0
	if u, ok := relayAddr.(*net.UDPAddr); ok && u != nil {
		port = u.Port
	}
	if port == 0 {
		if u, ok := conn.LocalAddr().(*net.UDPAddr); ok && u != nil {
			port = u.Port
		}
	}
	g.registry.Add(port)
	wrapped := &scopedRelayPacketConn{
		PacketConn: conn,
		relayIP:    g.relayIP,
		port:       port,
		registry:   g.registry,
	}
	return wrapped, relayAddr, nil
}

func (g *scopedRelayGenerator) AllocateConn(network string, requestedPort int) (net.Conn, net.Addr, error) {
	return g.inner.AllocateConn(network, requestedPort)
}

// TURNServer wraps an embedded pion/turn/v4 server using time-limited HMAC-SHA1 credentials.
type TURNServer struct {
	server *turn.Server
	secret string
	realm  string
	pubIP  string
	port   int
}

// GenerateTURNCredentials builds coturn-compatible REST API time-limited credentials.
func GenerateTURNCredentials(secret, user string, ttl time.Duration) (username, credential string) {
	expiry := time.Now().Add(ttl).Unix()
	username = fmt.Sprintf("%d:%s", expiry, user)
	mac := hmac.New(sha1.New, []byte(secret))
	mac.Write([]byte(username))
	credential = base64.StdEncoding.EncodeToString(mac.Sum(nil))
	return username, credential
}

var blockedTURNIPv6Prefixes = func() []*net.IPNet {
	cidrs := []string{
		"64:ff9b::/96", // NAT64 well-known prefix
		"2002::/16",    // 6to4
		"2001::/32",    // Teredo
	}
	out := make([]*net.IPNet, 0, len(cidrs))
	for _, c := range cidrs {
		_, n, err := net.ParseCIDR(c)
		if err == nil {
			out = append(out, n)
		}
	}
	return out
}()

// IsAllowedTURNPeerIP blocks SSRF targets (loopback, link-local/cloud metadata,
// unspecified, multicast, broadcast, reserved, 0.0.0.0/8, IPv6 transition prefixes,
// and private/CGNAT ranges when the TURN relay itself uses a public IP). The relay's
// own IP is permitted at the permission layer so same-instance relay-to-relay pairs
// can negotiate; actual destination port restriction and loopback rewrite are enforced
// in scopedRelayPacketConn.
func IsAllowedTURNPeerIP(relayIP, peerIP net.IP) bool {
	if peerIP == nil {
		return false
	}
	peerIP = normalizeIP(peerIP)
	relayIP = normalizeIP(relayIP)

	if peerIP.IsUnspecified() ||
		peerIP.IsLoopback() ||
		peerIP.IsLinkLocalUnicast() ||
		peerIP.IsLinkLocalMulticast() ||
		peerIP.IsMulticast() {
		return false
	}
	if len(peerIP) == net.IPv4len {
		// "This host on this network" (0.0.0.0/8), broadcast, and reserved Class E (240.0.0.0/4).
		if peerIP[0] == 0 || peerIP[0] >= 240 {
			return false
		}
	} else {
		for _, n := range blockedTURNIPv6Prefixes {
			if n.Contains(peerIP) {
				return false
			}
		}
	}
	if relayIP != nil && peerIP.Equal(relayIP) {
		return true
	}

	isPublicRelay := relayIP == nil || (!relayIP.IsPrivate() && !relayIP.IsLoopback())
	if isPublicRelay {
		if peerIP.IsPrivate() {
			return false
		}
		if len(peerIP) == net.IPv4len {
			// RFC 6598 CGNAT: 100.64.0.0/10
			if peerIP[0] == 100 && peerIP[1]&0xC0 == 64 {
				return false
			}
			// RFC 2544 benchmark/test net: 198.18.0.0/15
			if peerIP[0] == 198 && (peerIP[1] == 18 || peerIP[1] == 19) {
				return false
			}
		}
	}
	return true
}

// NewTURNPermissionHandler builds a TURN PermissionHandler that enforces IsAllowedTURNPeerIP.
func NewTURNPermissionHandler(relayIP net.IP) turn.PermissionHandler {
	return func(clientAddr net.Addr, peerIP net.IP) bool {
		return IsAllowedTURNPeerIP(relayIP, peerIP)
	}
}

func deriveTURNPassword(secret, username string) (string, bool) {
	parts := strings.SplitN(username, ":", 2)
	if len(parts) != 2 {
		return "", false
	}
	expiry, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil || time.Now().Unix() > expiry {
		return "", false
	}
	mac := hmac.New(sha1.New, []byte(secret))
	mac.Write([]byte(username))
	return base64.StdEncoding.EncodeToString(mac.Sum(nil)), true
}

// ValidateTURNCredential verifies expiry and HMAC-SHA1 signature and returns the derived auth key.
func ValidateTURNCredential(secret, realm, username, password string) (string, bool) {
	expected, ok := deriveTURNPassword(secret, username)
	if !ok {
		return "", false
	}
	if !hmac.Equal([]byte(expected), []byte(password)) {
		return "", false
	}
	return expected, true
}

// StartTURN starts an embedded UDP + TCP STUN/TURN relay server using a fixed
// UDP relay port range [minPort, maxPort].
func StartTURN(publicIP string, port, minPort, maxPort int, realm, secret string) (*TURNServer, error) {
	relayIP := net.ParseIP(publicIP)
	if relayIP == nil || relayIP.To4() == nil {
		return nil, fmt.Errorf("invalid turn public ipv4: %q", publicIP)
	}
	if err := ValidateTURNPortRange(minPort, maxPort); err != nil {
		return nil, err
	}

	udpConn, err := net.ListenPacket("udp4", fmt.Sprintf("0.0.0.0:%d", port))
	if err != nil {
		return nil, fmt.Errorf("listen turn udp: %w", err)
	}
	tuneUDPPacketConn(udpConn, turnUDPSocketBufferBytes)

	tcpListener, err := net.Listen("tcp4", fmt.Sprintf("0.0.0.0:%d", port))
	if err != nil {
		_ = udpConn.Close()
		return nil, fmt.Errorf("listen turn tcp: %w", err)
	}

	relayGen := newScopedRelayGenerator(relayIP, uint16(minPort), uint16(maxPort))
	permHandler := NewTURNPermissionHandler(relayIP)

	authHandler := func(username, r string, srcAddr net.Addr) ([]byte, bool) {
		password, ok := deriveTURNPassword(secret, username)
		if !ok {
			return nil, false
		}
		return turn.GenerateAuthKey(username, r, password), true
	}

	srv, err := turn.NewServer(turn.ServerConfig{
		Realm:       realm,
		AuthHandler: authHandler,
		PacketConnConfigs: []turn.PacketConnConfig{
			{
				PacketConn:            udpConn,
				RelayAddressGenerator: relayGen,
				PermissionHandler:     permHandler,
			},
		},
		ListenerConfigs: []turn.ListenerConfig{
			{
				Listener:              tcpListener,
				RelayAddressGenerator: relayGen,
				PermissionHandler:     permHandler,
			},
		},
	})
	if err != nil {
		_ = udpConn.Close()
		_ = tcpListener.Close()
		return nil, fmt.Errorf("start turn server: %w", err)
	}

	log.Printf("[turn] listening on 0.0.0.0:%d (udp+tcp), relay public ip=%s, udp relay range=%d-%d", port, publicIP, minPort, maxPort)
	return &TURNServer{
		server: srv,
		secret: secret,
		realm:  realm,
		pubIP:  publicIP,
		port:   port,
	}, nil
}

// Close stops the embedded TURN server.
func (t *TURNServer) Close() error {
	if t == nil || t.server == nil {
		return nil
	}
	return t.server.Close()
}
