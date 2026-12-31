package server

import (
	"testing"
	"time"
)

func TestLoginRateLimiter(t *testing.T) {
	rl := NewLoginRateLimiter(3, 2*time.Minute)
	now := time.Now()
	ip := "192.0.2.10"

	if ok, _ := rl.Allow(ip, now); !ok {
		t.Fatalf("expected fresh ip allowed")
	}
	if banned, _ := rl.RecordFailure(ip, now); banned {
		t.Fatalf("should not ban after 1 failure")
	}
	if banned, _ := rl.RecordFailure(ip, now); banned {
		t.Fatalf("should not ban after 2 failures")
	}
	if banned, retry := rl.RecordFailure(ip, now); !banned || retry != 2*time.Minute {
		t.Fatalf("expected ban after 3 failures, got banned=%v retry=%v", banned, retry)
	}
	if ok, retry := rl.Allow(ip, now.Add(30*time.Second)); ok || retry <= 0 {
		t.Fatalf("expected ip banned during window, got ok=%v retry=%v", ok, retry)
	}
	if ok, _ := rl.Allow(ip, now.Add(2*time.Minute+time.Second)); !ok {
		t.Fatalf("expected ip unbanned after expiry")
	}

	rl.RecordFailure(ip, now)
	rl.RecordFailure(ip, now)
	rl.RecordSuccess(ip)
	if banned, _ := rl.RecordFailure(ip, now); banned {
		t.Fatalf("expected success to reset failure count")
	}
}

func TestLoginRateLimiterWindowDecayAndCap(t *testing.T) {
	rl := NewLoginRateLimiter(2, time.Minute)
	now := time.Now()

	// Single failure decays after failureWindow (10m).
	rl.RecordFailure("198.51.100.1", now)
	if banned, _ := rl.RecordFailure("198.51.100.1", now.Add(11*time.Minute)); banned {
		t.Fatalf("expected failure counter to reset after failure window")
	}

	// Capacity bound evicts oldest entries.
	rl.maxEntries = 5
	for i := 0; i < 12; i++ {
		rl.RecordFailure("198.51.100."+string(rune('0'+i)), now.Add(time.Duration(i)*time.Second))
	}
	rl.mu.Lock()
	gotLen := len(rl.entries)
	rl.mu.Unlock()
	if gotLen > 6 {
		t.Fatalf("expected entries bounded near maxEntries=5, got %d", gotLen)
	}
}
