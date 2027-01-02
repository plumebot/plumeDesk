//go:build windows

package host

import (
	"log"
	"sync"

	"golang.org/x/sys/windows"
)

var (
	modWinMM            = windows.NewLazySystemDLL("winmm.dll")
	procTimeBeginPeriod = modWinMM.NewProc("timeBeginPeriod")
	procTimeEndPeriod   = modWinMM.NewProc("timeEndPeriod")
)

const timerPeriodMS = 1

// HighResTimer manages paired winmm.dll timeBeginPeriod(1) / timeEndPeriod(1) calls
// so 1ms timer resolution is enabled only while low-latency game streaming is active.
type HighResTimer struct {
	mu     sync.Mutex
	active bool
	closed bool
}

// NewHighResTimer creates an idle HighResTimer.
func NewHighResTimer() *HighResTimer {
	return &HighResTimer{}
}

// Enable raises the Windows multimedia timer resolution to 1ms if not already active or closed.
func (t *HighResTimer) Enable() {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed || t.active {
		return
	}
	r, _, err := procTimeBeginPeriod.Call(timerPeriodMS)
	if r != 0 {
		log.Printf("[timer] timeBeginPeriod(1) failed: ret=%d err=%v", r, err)
		return
	}
	t.active = true
}

// Disable restores the default Windows timer resolution if currently enabled.
func (t *HighResTimer) Disable() {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.active {
		return
	}
	_, _, _ = procTimeEndPeriod.Call(timerPeriodMS)
	t.active = false
}

// Close permanently disables the timer and guarantees a paired timeEndPeriod(1) call.
func (t *HighResTimer) Close() {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.closed = true
	if !t.active {
		return
	}
	_, _, _ = procTimeEndPeriod.Call(timerPeriodMS)
	t.active = false
}

// Active reports whether 1ms timer resolution is currently enabled by this instance.
func (t *HighResTimer) Active() bool {
	if t == nil {
		return false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.active
}
