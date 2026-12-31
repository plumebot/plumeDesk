//go:build windows

package main

import (
	"archive/zip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unsafe"
)

func TestNotifyIconDataWSize(t *testing.T) {
	if got := unsafe.Sizeof(notifyIconDataW{}); got != 168 {
		t.Fatalf("notifyIconDataW size = %d, want 168 (Win32 V1)", got)
	}
}

func TestToWSURL(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"", "ws://127.0.0.1:8443/ws"},
		{"HTTPS://example.com:8443", "wss://example.com:8443/ws"},
		{"https://example.com/ws", "wss://example.com/ws"},
		{"http://192.168.1.10:8443/", "ws://192.168.1.10:8443/ws"},
		{"ws://10.0.0.1:8443/ws/", "ws://10.0.0.1:8443/ws"},
		{"192.168.1.2:8443", "ws://192.168.1.2:8443/ws"},
	}
	for _, tc := range cases {
		if got := toWSURL(tc.in); got != tc.want {
			t.Fatalf("toWSURL(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestUpdaterValidation(t *testing.T) {
	if err := downloadAndApplyUpdate(nil, nil, "http://example.com/a.zip", strings.Repeat("a", 64)); err == nil {
		t.Fatalf("expected HTTP update URL to be rejected")
	}
	if err := downloadAndApplyUpdate(nil, nil, "https://example.com/a.zip", ""); err == nil {
		t.Fatalf("expected empty SHA-256 to be rejected")
	}
	if err := downloadAndApplyUpdate(nil, nil, "https://example.com/a.zip", "not-a-sha"); err == nil {
		t.Fatalf("expected invalid SHA-256 to be rejected")
	}
}

func TestUnzipDirBlocksZipSlip(t *testing.T) {
	dir := t.TempDir()
	zipPath := filepath.Join(dir, "evil.zip")
	f, err := os.Create(zipPath)
	if err != nil {
		t.Fatalf("create zip: %v", err)
	}
	zw := zip.NewWriter(f)
	w, err := zw.Create("../escape.txt")
	if err != nil {
		t.Fatalf("create entry: %v", err)
	}
	_, _ = w.Write([]byte("pwned"))
	_ = zw.Close()
	_ = f.Close()

	if err := unzipDir(zipPath, filepath.Join(dir, "out")); err == nil {
		t.Fatalf("expected zip-slip path to be rejected")
	}
}
