package host

import (
	"testing"
	"time"
)

func TestABRControllerAIMD(t *testing.T) {
	abr := NewABRController(4000)
	t0 := time.Now()

	// Severe congestion drops by 25%.
	br, changed := abr.OnFeedback(6.0, 20, 80, t0)
	if !changed || br != 3000 {
		t.Fatalf("expected drop to 3000, got br=%d changed=%v", br, changed)
	}

	// Within 2s cooldown, ignore another drop.
	br, changed = abr.OnFeedback(8.0, 30, 120, t0.Add(time.Second))
	if changed || br != 3000 {
		t.Fatalf("expected cooldown hold at 3000, got br=%d changed=%v", br, changed)
	}

	// Mild congestion after cooldown drops by 15%.
	br, changed = abr.OnFeedback(2.0, 10, 40, t0.Add(3*time.Second))
	if !changed || br != 2550 {
		t.Fatalf("expected mild drop to 2550, got br=%d changed=%v", br, changed)
	}

	// Recovery requires 3 consecutive good samples.
	t1 := t0.Add(6 * time.Second)
	if _, c := abr.OnFeedback(0.1, 5, 25, t1); c {
		t.Fatalf("should not increase on 1st good sample")
	}
	if _, c := abr.OnFeedback(0.1, 5, 25, t1.Add(time.Second)); c {
		t.Fatalf("should not increase on 2nd good sample")
	}
	br, changed = abr.OnFeedback(0.1, 5, 25, t1.Add(2*time.Second))
	if !changed || br <= 2550 {
		t.Fatalf("expected increase on 3rd good sample, got br=%d changed=%v", br, changed)
	}

	// Disabling ABR restores max bitrate and ignores feedback.
	abr.SetEnabled(false)
	if abr.CurrentKbps() != 4000 {
		t.Fatalf("expected max bitrate 4000 when disabled, got %d", abr.CurrentKbps())
	}
	if _, c := abr.OnFeedback(10.0, 100, 300, t1.Add(10*time.Second)); c {
		t.Fatalf("should not adjust when disabled")
	}

	// Re-enable and clamp down to min bitrate.
	abr.SetEnabled(true)
	abr.SetMaxKbps(900)
	br, changed = abr.OnFeedback(10.0, 50, 200, t1.Add(15*time.Second))
	if !changed || br != 675 {
		t.Fatalf("expected 675, got br=%d changed=%v", br, changed)
	}
	br, changed = abr.OnFeedback(10.0, 50, 200, t1.Add(18*time.Second))
	if !changed || br != defaultMinBitrateKbps {
		t.Fatalf("expected floor %d, got br=%d changed=%v", defaultMinBitrateKbps, br, changed)
	}
}

func TestABRQueueDelayGoodStreakAndMaxBoost(t *testing.T) {
	abr := NewABRController(4000)
	t0 := time.Now()

	// Establish a high baseline RTT (180ms): absolute RTT alone must NOT trigger congestion.
	if br, changed := abr.OnFeedback(0.0, 5, 180, t0); changed || br != 4000 {
		t.Fatalf("expected no drop at baseline RTT 180ms, got br=%d changed=%v", br, changed)
	}
	if br, changed := abr.OnFeedback(0.0, 5, 195, t0.Add(time.Second)); changed || br != 4000 {
		t.Fatalf("expected no drop for small queueDelay=15ms, got br=%d changed=%v", br, changed)
	}

	// queueDelay = 235 - 180 = 55ms (>45ms) triggers mild 15% drop.
	br, changed := abr.OnFeedback(0.0, 5, 235, t0.Add(3*time.Second))
	if !changed || br != 3400 {
		t.Fatalf("expected mild drop to 3400 on queueDelay=55ms, got br=%d changed=%v", br, changed)
	}

	// queueDelay = 290 - 180 = 110ms (>100ms) triggers severe 25% drop.
	br, changed = abr.OnFeedback(0.0, 5, 290, t0.Add(6*time.Second))
	if !changed || br != 2550 {
		t.Fatalf("expected severe drop to 2550 on queueDelay=110ms, got br=%d changed=%v", br, changed)
	}

	// Good streak resets after an increase (requires 3 fresh good samples again).
	tRec := t0.Add(9 * time.Second)
	for i := 0; i < 2; i++ {
		if _, c := abr.OnFeedback(0.0, 5, 185, tRec.Add(time.Duration(i)*time.Second)); c {
			t.Fatalf("unexpected increase before 3 good samples (i=%d)", i)
		}
	}
	br, changed = abr.OnFeedback(0.0, 5, 185, tRec.Add(2*time.Second))
	if !changed || br <= 2550 {
		t.Fatalf("expected increase on 3rd good sample, got br=%d changed=%v", br, changed)
	}
	afterInc := br
	if _, c := abr.OnFeedback(0.0, 5, 185, tRec.Add(5*time.Second)); c {
		t.Fatalf("expected goodStreak reset after increase (1st sample after inc should not raise)")
	}
	if _, c := abr.OnFeedback(0.0, 5, 185, tRec.Add(6*time.Second)); c {
		t.Fatalf("expected goodStreak reset after increase (2nd sample after inc should not raise)")
	}
	if br2, c := abr.OnFeedback(0.0, 5, 185, tRec.Add(7*time.Second)); !c || br2 <= afterInc {
		t.Fatalf("expected increase on 3rd sample after reset, got br=%d changed=%v", br2, c)
	}

	// Raising SetMaxKbps boosts currentKbps partway up immediately.
	beforeBoost := abr.CurrentKbps()
	abr.SetMaxKbps(8000)
	if got := abr.CurrentKbps(); got <= beforeBoost || got > 8000 {
		t.Fatalf("expected SetMaxKbps(8000) to boost currentKbps above %d (<=8000), got %d", beforeBoost, got)
	}

	// After 60s window expires (since last 185ms sample at tRec+7s), baseRTT drifts to the new RTT baseline.
	tLater := tRec.Add(68 * time.Second)
	if _, c := abr.OnFeedback(0.0, 5, 300, tLater); c {
		t.Fatalf("expected baseRTT window drift to 300ms without congestion drop")
	}
}
