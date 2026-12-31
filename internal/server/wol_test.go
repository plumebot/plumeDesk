package server

import (
	"bytes"
	"net"
	"testing"
	"time"
)

func TestBuildMagicPacket(t *testing.T) {
	pkt, err := BuildMagicPacket("AA:BB:CC:DD:EE:FF")
	if err != nil {
		t.Fatalf("BuildMagicPacket colon failed: %v", err)
	}
	for i := 0; i < 6; i++ {
		if pkt[i] != 0xFF {
			t.Fatalf("header byte %d = 0x%02X, want 0xFF", i, pkt[i])
		}
	}
	wantMAC := []byte{0xAA, 0xBB, 0xCC, 0xDD, 0xEE, 0xFF}
	for i := 0; i < 16; i++ {
		got := pkt[6+i*6 : 12+i*6]
		if !bytes.Equal(got, wantMAC) {
			t.Fatalf("repetition %d mismatch: got %x want %x", i, got, wantMAC)
		}
	}
	if _, err := BuildMagicPacket("aa-bb-cc-dd-ee-ff"); err != nil {
		t.Fatalf("BuildMagicPacket hyphen failed: %v", err)
	}
	if _, err := BuildMagicPacket("not-a-mac"); err == nil {
		t.Fatalf("expected error on invalid MAC")
	}
}

func TestSendWOLLoopback(t *testing.T) {
	ln, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen loopback: %v", err)
	}
	defer ln.Close()

	if err := SendWOL("11:22:33:44:55:66", ln.LocalAddr().String()); err != nil {
		t.Fatalf("SendWOL failed: %v", err)
	}
	_ = ln.SetReadDeadline(time.Now().Add(time.Second))
	buf := make([]byte, 256)
	n, _, err := ln.ReadFrom(buf)
	if err != nil {
		t.Fatalf("read wol packet: %v", err)
	}
	if n != 102 {
		t.Fatalf("wol packet size = %d, want 102", n)
	}
}
