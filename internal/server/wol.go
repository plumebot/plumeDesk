package server

import (
	"errors"
	"fmt"
	"net"
	"strings"
)

// BuildMagicPacket constructs a 102-byte Wake-on-LAN Magic Packet for a 6-byte MAC address.
func BuildMagicPacket(mac string) ([102]byte, error) {
	var pkt [102]byte
	hw, err := net.ParseMAC(strings.TrimSpace(mac))
	if err != nil || len(hw) != 6 {
		return pkt, fmt.Errorf("invalid MAC address: %q", mac)
	}
	for i := 0; i < 6; i++ {
		pkt[i] = 0xFF
	}
	for i := 0; i < 16; i++ {
		copy(pkt[6+i*6:], hw)
	}
	return pkt, nil
}

// SendWOL broadcasts a Wake-on-LAN Magic Packet.
// When targetAddr is non-empty, sends directly to that host:port; otherwise broadcasts on ports 9 and 7.
func SendWOL(mac string, targetAddr string) error {
	pkt, err := BuildMagicPacket(mac)
	if err != nil {
		return err
	}

	var targets []string
	if targetAddr != "" {
		targets = append(targets, targetAddr)
	} else {
		targets = append(targets, "255.255.255.255:9", "255.255.255.255:7")
		targets = append(targets, localBroadcastTargets(9)...)
	}

	conn, err := net.ListenPacket("udp4", ":0")
	if err != nil {
		return fmt.Errorf("open udp socket: %w", err)
	}
	defer conn.Close()

	sent := 0
	var lastErr error
	for _, t := range targets {
		addr, rerr := net.ResolveUDPAddr("udp4", t)
		if rerr != nil {
			lastErr = rerr
			continue
		}
		if _, werr := conn.WriteTo(pkt[:], addr); werr != nil {
			lastErr = werr
			continue
		}
		sent++
	}
	if sent == 0 {
		if lastErr == nil {
			lastErr = errors.New("no broadcast targets available")
		}
		return lastErr
	}
	return nil
}

func localBroadcastTargets(port int) []string {
	var out []string
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return out
	}
	for _, a := range addrs {
		ipNet, ok := a.(*net.IPNet)
		if !ok || ipNet.IP.IsLoopback() {
			continue
		}
		ip4 := ipNet.IP.To4()
		if ip4 == nil || len(ipNet.Mask) != 4 {
			continue
		}
		bcast := make(net.IP, 4)
		for i := 0; i < 4; i++ {
			bcast[i] = ip4[i] | ^ipNet.Mask[i]
		}
		out = append(out, fmt.Sprintf("%s:%d", bcast.String(), port))
	}
	return out
}
