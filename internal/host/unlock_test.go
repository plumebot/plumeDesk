//go:build windows

package host

import (
	"bytes"
	"path/filepath"
	"testing"
)

func TestZeroBytes(t *testing.T) {
	b := []byte("super-secret-pin-1234")
	zeroBytes(b)
	for i, v := range b {
		if v != 0 {
			t.Fatalf("byte[%d] = %d, want 0", i, v)
		}
	}
}

func TestUnlockManagerDPAPIRoundTrip(t *testing.T) {
	dir := t.TempDir()
	store := filepath.Join(dir, "unlock.dpapi")
	m := NewUnlockManagerAt(store)

	if m.Configured() || m.AutoUnlockEnabled() {
		t.Fatalf("expected fresh manager unconfigured and disabled")
	}

	autoOn := true
	if err := m.Save("P@ssw0rd!2027", &autoOn); err != nil {
		t.Fatalf("Save failed: %v", err)
	}
	if !m.Configured() || !m.AutoUnlockEnabled() {
		t.Fatalf("expected configured=true autoUnlock=true after Save")
	}

	m.mu.Lock()
	plain, err := m.loadSecretBytesLocked()
	m.mu.Unlock()
	if err != nil {
		t.Fatalf("loadSecretBytesLocked failed: %v", err)
	}
	if !bytes.Equal(plain, []byte("P@ssw0rd!2027")) {
		t.Fatalf("decrypted secret mismatch")
	}
	zeroBytes(plain)

	// Empty secret should preserve saved secret and only update auto-unlock toggle.
	autoOff := false
	if err := m.Save("", &autoOff); err != nil {
		t.Fatalf("Save toggle-only failed: %v", err)
	}
	if !m.Configured() || m.AutoUnlockEnabled() {
		t.Fatalf("expected configured=true autoUnlock=false after toggle update")
	}

	m2 := NewUnlockManagerAt(store)
	if !m2.Configured() || m2.AutoUnlockEnabled() {
		t.Fatalf("expected persisted state across reload")
	}

	if err := m2.Clear(); err != nil {
		t.Fatalf("Clear failed: %v", err)
	}
	if m2.Configured() || m2.AutoUnlockEnabled() {
		t.Fatalf("expected cleared state")
	}
}
