package host

import (
	"math"
	"sync"
	"time"
)

const defaultMinBitrateKbps = 600

// ABRController is a lightweight AIMD bitrate controller driven by client WebRTC feedback.
type ABRController struct {
	mu           sync.Mutex
	enabled      bool
	minKbps      int
	maxKbps      int
	currentKbps  int
	lastChangeAt time.Time
	goodStreak   int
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
	a.maxKbps = maxKbps
	a.goodStreak = 0
	if !a.enabled || a.currentKbps > maxKbps {
		a.currentKbps = maxKbps
	}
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

	next := a.currentKbps
	severe := lossPct >= 5.0 || (lossPct >= 2.5 && rttMs >= 150)
	mild := !severe && (lossPct >= 1.5 || jitterMs >= 45 || rttMs >= 220)
	good := lossPct < 0.5 && jitterMs < 25 && (rttMs == 0 || rttMs < 120)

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
	return a.currentKbps, true
}
