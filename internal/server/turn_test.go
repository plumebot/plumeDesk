package server

import (
	"bytes"
	"errors"
	"net"
	"testing"
	"time"
)

func TestValidateTURNPortRange(t *testing.T) {
	valid := [][2]int{
		{1, 1},
		{49160, 49259},
		{1024, 65535},
	}
	for _, tc := range valid {
		if err := ValidateTURNPortRange(tc[0], tc[1]); err != nil {
			t.Fatalf("expected valid range %d-%d, got err=%v", tc[0], tc[1], err)
		}
	}

	invalid := [][2]int{
		{0, 49259},
		{49160, 0},
		{-1, 100},
		{49260, 49259},
		{49160, 65536},
	}
	for _, tc := range invalid {
		if err := ValidateTURNPortRange(tc[0], tc[1]); err == nil {
			t.Fatalf("expected invalid range %d-%d to fail", tc[0], tc[1])
		}
		if _, err := StartTURN("203.0.113.10", 0, tc[0], tc[1], "plumedesk", "sec"); err == nil {
			t.Fatalf("expected StartTURN to reject invalid range %d-%d", tc[0], tc[1])
		}
	}
}

func TestScopedRelaySSRFAndLoopbackRelayToRelay(t *testing.T) {
	relayIP := net.ParseIP("203.0.113.10")
	gen := newScopedRelayGenerator(relayIP, 49160, 49259)
	if err := gen.Validate(); err != nil {
		t.Fatalf("Validate failed: %v", err)
	}

	connA, addrA, err := gen.AllocatePacketConn("udp4", 0)
	if err != nil {
		t.Fatalf("AllocatePacketConn A failed: %v", err)
	}
	defer connA.Close()

	connB, addrB, err := gen.AllocatePacketConn("udp4", 0)
	if err != nil {
		t.Fatalf("AllocatePacketConn B failed: %v", err)
	}
	defer connB.Close()

	udpA, ok := addrA.(*net.UDPAddr)
	if !ok || udpA.Port < 49160 || udpA.Port > 49259 {
		t.Fatalf("allocated port A out of range: %v", addrA)
	}
	udpB, ok := addrB.(*net.UDPAddr)
	if !ok || udpB.Port < 49160 || udpB.Port > 49259 {
		t.Fatalf("allocated port B out of range: %v", addrB)
	}

	// Non-TURN UDP socket on localhost must NOT be reachable through relay self IP.
	dummy, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen dummy udp: %v", err)
	}
	defer dummy.Close()
	dummyPort := dummy.LocalAddr().(*net.UDPAddr).Port

	if _, err := connA.WriteTo([]byte("ssrf"), &net.UDPAddr{IP: relayIP, Port: dummyPort}); !errors.Is(err, ErrTURNRelayPeerPortBlocked) {
		t.Fatalf("expected SSRF to dummy port %d to be blocked, got err=%v", dummyPort, err)
	}
	if _, err := connA.WriteTo([]byte("ssh"), &net.UDPAddr{IP: relayIP, Port: 22}); !errors.Is(err, ErrTURNRelayPeerPortBlocked) {
		t.Fatalf("expected SSRF to port 22 to be blocked, got err=%v", err)
	}

	_ = dummy.SetReadDeadline(time.Now().Add(80 * time.Millisecond))
	tmp := make([]byte, 64)
	if n, _, err := dummy.ReadFrom(tmp); err == nil && n > 0 {
		t.Fatalf("dummy socket unexpectedly received %d bytes", n)
	}

	// Active TURN relay-to-relay packet must loop back via 127.0.0.1 and restore src IP to relayIP.
	payload := []byte("hello-r2r")
	if n, err := connA.WriteTo(payload, &net.UDPAddr{IP: relayIP, Port: udpB.Port}); err != nil || n != len(payload) {
		t.Fatalf("relay-to-relay WriteTo failed: n=%d err=%v", n, err)
	}

	_ = connB.SetReadDeadline(time.Now().Add(time.Second))
	buf := make([]byte, 64)
	n, srcAddr, err := connB.ReadFrom(buf)
	if err != nil {
		t.Fatalf("connB ReadFrom failed: %v", err)
	}
	if !bytes.Equal(buf[:n], payload) {
		t.Fatalf("unexpected payload: got %q want %q", buf[:n], payload)
	}
	srcUDP, ok := srcAddr.(*net.UDPAddr)
	if !ok || !srcUDP.IP.Equal(relayIP) || srcUDP.Port != udpA.Port {
		t.Fatalf("expected src addr rewritten to %s:%d, got %v", relayIP, udpA.Port, srcAddr)
	}

	// Second packet reuses the exact same cached read-only *net.UDPAddr pointer.
	if n, err := connA.WriteTo(payload, &net.UDPAddr{IP: relayIP, Port: udpB.Port}); err != nil || n != len(payload) {
		t.Fatalf("second relay-to-relay WriteTo failed: n=%d err=%v", n, err)
	}
	_ = connB.SetReadDeadline(time.Now().Add(time.Second))
	_, srcAddr2, err := connB.ReadFrom(buf)
	if err != nil {
		t.Fatalf("connB second ReadFrom failed: %v", err)
	}
	if srcAddr2 != srcAddr {
		t.Fatalf("expected cached relay address pointer reuse, got %p vs %p", srcAddr2, srcAddr)
	}

	// Closing connB removes its port from the active registry; subsequent writes must be blocked.
	if err := connB.Close(); err != nil {
		t.Fatalf("connB Close failed: %v", err)
	}
	if _, err := connA.WriteTo([]byte("after-close"), &net.UDPAddr{IP: relayIP, Port: udpB.Port}); !errors.Is(err, ErrTURNRelayPeerPortBlocked) {
		t.Fatalf("expected closed relay port %d to be blocked, got err=%v", udpB.Port, err)
	}
}

func TestTURNPeerIPBlocksZeroNetAndIPv6TransitionsAndRejectsIPv6PublicIP(t *testing.T) {
	relayIP := net.ParseIP("203.0.113.10")
	blocked := []string{
		"0.0.0.0",
		"0.1.2.3",
		"0.255.255.255",
		"127.0.0.1",
		"169.254.169.254",
		"10.0.0.1",
		"100.64.0.1",
		"64:ff9b::192.0.2.1",
		"2002:cb00:710a::1",
		"2001:0000:4136:e378:8000:63bf:3fff:fdd2",
	}
	for _, s := range blocked {
		ip := net.ParseIP(s)
		if IsAllowedTURNPeerIP(relayIP, ip) {
			t.Errorf("expected peer IP %s to be blocked", s)
		}
	}
	if !IsAllowedTURNPeerIP(relayIP, net.ParseIP("8.8.8.8")) {
		t.Errorf("expected public IP 8.8.8.8 to be allowed")
	}
	if _, err := StartTURN("2001:db8::1", 0, 49160, 49259, "plumedesk", "sec"); err == nil {
		t.Fatalf("expected StartTURN to reject IPv6 publicIP")
	}
}
