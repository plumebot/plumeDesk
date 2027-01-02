package host

import (
	"math"
	"sync"
	"time"
)

const (
	defaultMinBitrateKbps = 600
	baseRTTWindow         = 60 * time.Second
)

type rttSample struct {
	rttMs int
	at    time.Time
}

// ABRController is a lightweight AIMD bitrate controller driven by client WebRTC feedback.
type ABRController struct {
	mu           sync.Mutex
	enabled      bool
	minKbps      int
	maxKbps      int
	currentKbps  int
	lastChangeAt time.Time
	goodStreak   int
	baseRTT      int
	baseSamples  []rttSample
}

func NewABRController(maxKbps int) *ABRController {
	if maxKbps < defaultMinBitrateKbps {
		maxKbps = defaultMinBitrateKbps
	}
	return &ABRController{
		enabled:     true,
		minKbps:     defaultMinBitrateKbps,
		maxKbps:     maxKbps,
		currentKbps: maxKbps,
	}
}

func (a *ABRController) SetEnabled(enabled bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.enabled = enabled
	a.goodStreak = 0
	if !enabled {
		a.currentKbps = a.maxKbps
	}
}

func (a *ABRController) SetMaxKbps(maxKbps int) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if maxKbps < a.minKbps {
		maxKbps = a.minKbps
	}
	oldMax := a.maxKbps
	a.maxKbps = maxKbps
	a.goodStreak = 0
	if !a.enabled || a.currentKbps > maxKbps {
		a.currentKbps = maxKbps
	} else if maxKbps > oldMax {
		// Jump current bitrate partway toward the newly raised cap so users see faster ramp-up.
		boost := (maxKbps - oldMax) / 2
		if a.currentKbps+boost > maxKbps {
			a.currentKbps = maxKbps
		} else {
			a.currentKbps += boost
		}
	}
}

func (a *ABRController) updateBaseRTTLocked(rttMs int, now time.Time) int {
	if rttMs <= 0 {
		return a.baseRTT
	}
	cutoff := now.Add(-baseRTTWindow)
	keep := a.baseSamples[:0]
	for _, s := range a.baseSamples {
		if !s.at.Before(cutoff) {
			keep = append(keep, s)
		}
	}
	// Coalesce samples within the same second by keeping the minimum RTT.
	if n := len(keep); n > 0 && now.Sub(keep[n-1].at) < time.Second {
		if rttMs < keep[n-1].rttMs {
			keep[n-1].rttMs = rttMs
		}
		keep[n-1].at = now
	} else {
		keep = append(keep, rttSample{rttMs: rttMs, at: now})
		if len(keep) > 64 {
			keep = keep[len(keep)-64:]
		}
	}
	a.baseSamples = keep

	minRTT := keep[0].rttMs
	for _, s := range keep[1:] {
		if s.rttMs < minRTT {
			minRTT = s.rttMs
		}
	}
	a.baseRTT = minRTT
	return minRTT
}

func (a *ABRController) CurrentKbps() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.currentKbps
}

func (a *ABRController) MaxKbps() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.maxKbps
}

// OnFeedback ingests packet loss %, jitter (ms), and RTT (ms), returning the new target
// bitrate and true when the encoder bitrate should be updated.
func (a *ABRController) OnFeedback(lossPct, jitterMs float64, rttMs int, now time.Time) (int, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()

	if !a.enabled {
		return a.currentKbps, false
	}

	if math.IsNaN(lossPct) || math.IsInf(lossPct, 0) || lossPct < 0 {
		lossPct = 0
	} else if lossPct > 100 {
		lossPct = 100
	}
	if math.IsNaN(jitterMs) || math.IsInf(jitterMs, 0) || jitterMs < 0 {
		jitterMs = 0
	} else if jitterMs > 10000 {
		jitterMs = 10000
	}
	if rttMs < 0 {
		rttMs = 0
	} else if rttMs > 60000 {
		rttMs = 60000
	}

	queueDelay := 0
	if rttMs > 0 {
		baseRTT := a.updateBaseRTTLocked(rttMs, now)
		if rttMs > baseRTT {
			queueDelay = rttMs - baseRTT
		}
	}

	next := a.currentKbps
	severe := lossPct >= 5.0 || queueDelay > 100
	mild := !severe && (lossPct >= 1.5 || jitterMs >= 45 || queueDelay > 45)
	good := lossPct < 0.5 && jitterMs < 25 && (rttMs == 0 || queueDelay < 25)
	increased := false

	if severe || mild {
		a.goodStreak = 0
		if !a.lastChangeAt.IsZero() && now.Sub(a.lastChangeAt) < 2*time.Second {
			return a.currentKbps, false
		}
		factor := 0.85
		if severe {
			factor = 0.75
		}
		next = int(float64(a.currentKbps) * factor)
		if next < a.minKbps {
			next = a.minKbps
		}
	} else if good {
		a.goodStreak++
		if a.goodStreak < 3 {
			return a.currentKbps, false
		}
		if a.currentKbps >= a.maxKbps {
			a.goodStreak = 0
			return a.currentKbps, false
		}
		if !a.lastChangeAt.IsZero() && now.Sub(a.lastChangeAt) < 2*time.Second {
			return a.currentKbps, false
		}
		step := a.maxKbps / 12
		if step < 250 {
			step = 250
		}
		next = a.currentKbps + step
		if next > a.maxKbps {
			next = a.maxKbps
		}
		increased = true
	} else {
		a.goodStreak = 0
		return a.currentKbps, false
	}

	if next == a.currentKbps {
		return a.currentKbps, false
	}
	diff := next - a.currentKbps
	if diff < 0 {
		diff = -diff
	}
	atBoundary := next == a.minKbps || next == a.maxKbps
	if diff < 150 && !atBoundary {
		return a.currentKbps, false
	}

	a.currentKbps = next
	a.lastChangeAt = now
	if increased {
		a.goodStreak = 0
	}
	return a.currentKbps, true
}
