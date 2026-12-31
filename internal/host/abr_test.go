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
