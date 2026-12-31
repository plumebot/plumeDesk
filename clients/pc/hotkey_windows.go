//go:build windows

package main

import (
	"runtime"
	"sync"
	"sync/atomic"
	"syscall"
	"unsafe"
)

const (
	whKeyboardLL = 13
	wmQuit       = 0x0012
	wmKeyDown    = 0x0100
	wmKeyUp      = 0x0101
	wmSysKeyDown = 0x0104
	wmSysKeyUp   = 0x0105
	pmNoRemove   = 0x0000
	vkLWin       = 0x5B
	vkRWin       = 0x5C
	vkTab        = 0x09
	llkhfAltDown = 0x20
)

type kbdLLHookStruct struct {
	VkCode      uint32
	ScanCode    uint32
	Flags       uint32
	Time        uint32
	DwExtraInfo uintptr
}

type hotkeyEvent struct {
	code string
	down bool
}

var (
	procSetWindowsHookExW    = modUser32.NewProc("SetWindowsHookExW")
	procUnhookWindowsHookEx  = modUser32.NewProc("UnhookWindowsHookEx")
	procCallNextHookEx       = modUser32.NewProc("CallNextHookEx")
	procPeekMessageW         = modUser32.NewProc("PeekMessageW")
	procPostThreadMessageW   = modUser32.NewProc("PostThreadMessageW")
	procGetCurrentThreadId   = modKernel32.NewProc("GetCurrentThreadId")
	procGetForegroundWindow  = modUser32.NewProc("GetForegroundWindow")
	procGetWindowThreadPID   = modUser32.NewProc("GetWindowThreadProcessId")
	procGetCurrentProcessId  = modKernel32.NewProc("GetCurrentProcessId")
	procRtlMoveMemory        = modKernel32.NewProc("RtlMoveMemory")
	activeHotkeyController   atomic.Pointer[hotkeyController]
	globalHotkeyHookCallback = syscall.NewCallback(lowLevelKeyboardProc)
)

func isOwnWindowForeground() bool {
	hwnd, _, _ := procGetForegroundWindow.Call()
	if hwnd == 0 {
		return false
	}
	var fgPID uint32
	procGetWindowThreadPID.Call(hwnd, uintptr(unsafe.Pointer(&fgPID)))
	curPID, _, _ := procGetCurrentProcessId.Call()
	return fgPID == uint32(curPID)
}

func lowLevelKeyboardProc(nCode uintptr, wParam uintptr, lParam uintptr) uintptr {
	if int32(nCode) >= 0 && lParam != 0 && isOwnWindowForeground() {
		var ks kbdLLHookStruct
		procRtlMoveMemory.Call(
			uintptr(unsafe.Pointer(&ks)),
			lParam,
			unsafe.Sizeof(ks),
		)
		var code string
		switch ks.VkCode {
		case vkLWin:
			code = "MetaLeft"
		case vkRWin:
			code = "MetaRight"
		case vkTab:
			if (ks.Flags & llkhfAltDown) != 0 {
				code = "Tab"
			}
		}
		if code != "" {
			down := wParam == wmKeyDown || wParam == wmSysKeyDown
			if wParam == wmKeyDown || wParam == wmSysKeyDown || wParam == wmKeyUp || wParam == wmSysKeyUp {
				if hc := activeHotkeyController.Load(); hc != nil {
					select {
					case hc.eventCh <- hotkeyEvent{code: code, down: down}:
					default:
					}
				}
			}
			// Swallow local Win / Alt+Tab so they are forwarded solely to the remote session.
			return 1
		}
	}
	r, _, _ := procCallNextHookEx.Call(0, nCode, wParam, lParam)
	return r
}

type hotkeyController struct {
	mu       sync.Mutex
	enabled  bool
	threadID uint32
	done     chan struct{}
	eventCh  chan hotkeyEvent
	onKey    func(code string, down bool)
	stopOnce sync.Once
	stopDisp chan struct{}
}

func newHotkeyController() *hotkeyController {
	hc := &hotkeyController{
		eventCh:  make(chan hotkeyEvent, 64),
		stopDisp: make(chan struct{}),
	}
	go hc.dispatchLoop()
	return hc
}

func (h *hotkeyController) SetKeyHandler(fn func(code string, down bool)) {
	h.mu.Lock()
	h.onKey = fn
	h.mu.Unlock()
}

func (h *hotkeyController) dispatchLoop() {
	for {
		select {
		case <-h.stopDisp:
			return
		case ev := <-h.eventCh:
			h.mu.Lock()
			cb := h.onKey
			h.mu.Unlock()
			if cb != nil {
				cb(ev.code, ev.down)
			}
		}
	}
}

func (h *hotkeyController) Close() {
	h.SetEnabled(false)
	h.stopOnce.Do(func() {
		close(h.stopDisp)
	})
}

func (h *hotkeyController) SetEnabled(enabled bool) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if enabled == h.enabled {
		return h.enabled
	}
	if !enabled {
		tid := h.threadID
		done := h.done
		h.threadID = 0
		h.done = nil
		h.enabled = false
		activeHotkeyController.CompareAndSwap(h, nil)
		if tid != 0 {
			procPostThreadMessageW.Call(uintptr(tid), wmQuit, 0, 0)
		}
		if done != nil {
			h.mu.Unlock()
			<-done
			h.mu.Lock()
		}
		return false
	}

	type initResult struct {
		tid uint32
		ok  bool
	}
	ready := make(chan initResult, 1)
	done := make(chan struct{})
	activeHotkeyController.Store(h)

	go func() {
		defer close(done)
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()

		// Ensure this OS thread has a message queue before PostThreadMessageW can ever target it.
		var initMsg winMsg
		procPeekMessageW.Call(uintptr(unsafe.Pointer(&initMsg)), 0, 0, 0, pmNoRemove)

		tid, _, _ := procGetCurrentThreadId.Call()
		hInst, _, _ := procGetModuleHandleW.Call(0)
		hook, _, _ := procSetWindowsHookExW.Call(whKeyboardLL, globalHotkeyHookCallback, hInst, 0)
		if hook == 0 {
			ready <- initResult{ok: false}
			return
		}
		ready <- initResult{tid: uint32(tid), ok: true}

		var m winMsg
		for {
			ret, _, _ := procGetMessageW.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0)
			if int32(ret) <= 0 {
				break
			}
			procTranslateMessage.Call(uintptr(unsafe.Pointer(&m)))
			procDispatchMessageW.Call(uintptr(unsafe.Pointer(&m)))
		}
		procUnhookWindowsHookEx.Call(hook)
	}()

	res := <-ready
	if !res.ok {
		activeHotkeyController.CompareAndSwap(h, nil)
		<-done
		return false
	}
	h.threadID = res.tid
	h.done = done
	h.enabled = true
	return true
}
