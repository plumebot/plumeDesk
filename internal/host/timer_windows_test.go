//go:build windows

package host

import (
	"sync/atomic"
	"testing"
	"time"
)

func TestHighResTimerLifecycle(t *testing.T) {
	tm := NewHighResTimer()
	if tm.Active() {
		t.Fatalf("expected new timer to start inactive")
	}

	tm.Enable()
	if !tm.Active() {
		t.Fatalf("expected timer to be active after Enable")
	}
	// Idempotent Enable
	tm.Enable()
	if !tm.Active() {
		t.Fatalf("expected timer to remain active after duplicate Enable")
	}

	tm.Disable()
	if tm.Active() {
		t.Fatalf("expected timer to be inactive after Disable")
	}
	// Idempotent Disable
	tm.Disable()

	// Re-enable before Close
	tm.Enable()
	if !tm.Active() {
		t.Fatalf("expected timer to re-enable")
	}
	tm.Close()
	if tm.Active() {
		t.Fatalf("expected timer to be inactive after Close")
	}

	// Enable after Close must be a no-op
	tm.Enable()
	if tm.Active() {
		t.Fatalf("expected closed timer not to re-enable")
	}
}

func TestPeerSessionDisconnectTimer(t *testing.T) {
	ps := &PeerSession{}
	var fired atomic.Int32

	// Cancelled before expiry must not fire.
	ps.startDisconnectTimer(150*time.Millisecond, func() {
		fired.Add(1)
	})
	time.Sleep(30 * time.Millisecond)
	ps.cancelDisconnectTimer()
	time.Sleep(180 * time.Millisecond)
	if fired.Load() != 0 {
		t.Fatalf("expected cancelled disconnect timer not to fire, got %d", fired.Load())
	}

	// Uncancelled timer must fire once.
	done := make(chan struct{}, 1)
	ps.startDisconnectTimer(40*time.Millisecond, func() {
		fired.Add(1)
		done <- struct{}{}
	})
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatalf("expected disconnect timer to fire")
	}
	if fired.Load() != 1 {
		t.Fatalf("expected disconnect timer to fire once, got %d", fired.Load())
	}
}
