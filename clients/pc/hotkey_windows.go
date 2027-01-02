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
	vkLWin             = 0x5B
	vkRWin             = 0x5C
	vkTab              = 0x09
	llkhfAltDown       = 0x20
	evSystemForeground = 0x0003
	wineventOutCtx     = 0x0000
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
	procSetWinEventHook      = modUser32.NewProc("SetWinEventHook")
	procUnhookWinEvent       = modUser32.NewProc("UnhookWinEvent")
	activeHotkeyController   atomic.Pointer[hotkeyController]
	activeFgWatcher          atomic.Pointer[foregroundWatcher]
	globalHotkeyHookCallback = syscall.NewCallback(lowLevelKeyboardProc)
	fgWinEventCallback       = syscall.NewCallback(foregroundWinEventProc)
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
	if int32(nCode) >= 0 && lParam != 0 {
		var ks kbdLLHookStruct
		procRtlMoveMemory.Call(
			uintptr(unsafe.Pointer(&ks)),
			lParam,
			unsafe.Sizeof(ks),
		)
		hc := activeHotkeyController.Load()
		var code string
		var swallowedFlag *atomic.Bool
		switch ks.VkCode {
		case vkLWin:
			code = "MetaLeft"
			if hc != nil {
				swallowedFlag = &hc.swallowedLWin
			}
		case vkRWin:
			code = "MetaRight"
			if hc != nil {
				swallowedFlag = &hc.swallowedRWin
			}
		case vkTab:
			if hc != nil && ((ks.Flags&llkhfAltDown) != 0 || hc.swallowedTab.Load()) {
				code = "Tab"
				swallowedFlag = &hc.swallowedTab
			} else if (ks.Flags & llkhfAltDown) != 0 {
				code = "Tab"
			}
		}
		if code != "" && hc != nil {
			isDown := wParam == wmKeyDown || wParam == wmSysKeyDown
			isUp := wParam == wmKeyUp || wParam == wmSysKeyUp
			if isDown && isOwnWindowForeground() {
				if swallowedFlag != nil {
					swallowedFlag.Store(true)
				}
				select {
				case hc.eventCh <- hotkeyEvent{code: code, down: true}:
				default:
				}
				// Swallow local Win / Alt+Tab so they are forwarded solely to the remote session.
				return 1
			}
			if isUp && swallowedFlag != nil && swallowedFlag.CompareAndSwap(true, false) {
				select {
				case hc.eventCh <- hotkeyEvent{code: code, down: false}:
				default:
				}
				return 1
			}
		}
	}
	r, _, _ := procCallNextHookEx.Call(0, nCode, wParam, lParam)
	return r
}

type hotkeyController struct {
	opMu          sync.Mutex
	mu            sync.Mutex
	enabled       bool
	threadID      uint32
	done          chan struct{}
	eventCh       chan hotkeyEvent
	onKey         func(code string, down bool)
	swallowedLWin atomic.Bool
	swallowedRWin atomic.Bool
	swallowedTab  atomic.Bool
	stopOnce      sync.Once
	stopDisp      chan struct{}
}

func newHotkeyController() *hotkeyController {
	hc := &hotkeyController{
		eventCh:  make(chan hotkeyEvent, 64),
		stopDisp: make(chan struct{}),
	}
	go hc.dispatchLoop()
	return hc
}

func (h *hotkeyController) resetSwallowedFlags() {
	h.swallowedLWin.Store(false)
	h.swallowedRWin.Store(false)
	h.swallowedTab.Store(false)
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
	h.opMu.Lock()
	defer h.opMu.Unlock()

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
		h.resetSwallowedFlags()
		if tid != 0 {
			procPostThreadMessageW.Call(uintptr(tid), wmQuit, 0, 0)
		}
		if done != nil {
			<-done
		}
		return false
	}

	h.resetSwallowedFlags()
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
		h.resetSwallowedFlags()
		<-done
		return false
	}
	h.threadID = res.tid
	h.done = done
	h.enabled = true
	return true
}

func foregroundWinEventProc(hHook, event, hwnd uintptr, idObject, idChild int32, idThread, time uint32) uintptr {
	fw := activeFgWatcher.Load()
	if fw == nil {
		return 0
	}
	fw.notifyCurrent()
	return 0
}

type foregroundWatcher struct {
	mu       sync.Mutex
	threadID uint32
	done     chan struct{}
	dispDone chan struct{}
	eventCh  chan bool
	stopCh   chan struct{}
	closed   bool
	lastFg   atomic.Int32
	onChange func(fg bool)
}

func (fw *foregroundWatcher) notifyCurrent() {
	fg := isOwnWindowForeground()
	next := int32(0)
	if fg {
		next = 1
	}
	if fw.lastFg.Swap(next) == next {
		return
	}
	if fw.onChange == nil {
		return
	}
	select {
	case fw.eventCh <- fg:
	default:
		// Drop stale queued state and enqueue the latest value without blocking the hook thread.
		select {
		case <-fw.eventCh:
		default:
		}
		select {
		case fw.eventCh <- fg:
		default:
		}
	}
}

func startForegroundWatcher(onChange func(fg bool)) *foregroundWatcher {
	fw := &foregroundWatcher{
		onChange: onChange,
		done:     make(chan struct{}),
		dispDone: make(chan struct{}),
		eventCh:  make(chan bool, 16),
		stopCh:   make(chan struct{}),
	}
	fw.lastFg.Store(-1)
	activeFgWatcher.Store(fw)

	go func() {
		defer close(fw.dispDone)
		for {
			select {
			case <-fw.stopCh:
				return
			case fg := <-fw.eventCh:
				if fw.onChange != nil {
					fw.onChange(fg)
				}
			}
		}
	}()

	ready := make(chan uint32, 1)
	go func() {
		defer close(fw.done)
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()

		// Ensure this OS thread has a message queue before PostThreadMessageW can target it.
		var initMsg winMsg
		procPeekMessageW.Call(uintptr(unsafe.Pointer(&initMsg)), 0, 0, 0, pmNoRemove)

		tid, _, _ := procGetCurrentThreadId.Call()
		hook, _, _ := procSetWinEventHook.Call(
			evSystemForeground,
			evSystemForeground,
			0,
			fgWinEventCallback,
			0, 0,
			wineventOutCtx,
		)
		if hook == 0 {
			activeFgWatcher.CompareAndSwap(fw, nil)
			ready <- 0
			return
		}
		ready <- uint32(tid)
		fw.notifyCurrent()

		var m winMsg
		for {
			ret, _, _ := procGetMessageW.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0)
			if int32(ret) <= 0 {
				break
			}
			procTranslateMessage.Call(uintptr(unsafe.Pointer(&m)))
			procDispatchMessageW.Call(uintptr(unsafe.Pointer(&m)))
		}
		procUnhookWinEvent.Call(hook)
	}()

	tid := <-ready
	if tid == 0 {
		close(fw.stopCh)
		<-fw.done
		<-fw.dispDone
		return nil
	}
	fw.mu.Lock()
	fw.threadID = tid
	fw.mu.Unlock()
	return fw
}

func (fw *foregroundWatcher) Close() {
	if fw == nil {
		return
	}
	fw.mu.Lock()
	if fw.closed {
		done := fw.done
		dispDone := fw.dispDone
		fw.mu.Unlock()
		<-done
		<-dispDone
		return
	}
	fw.closed = true
	tid := fw.threadID
	fw.threadID = 0
	done := fw.done
	dispDone := fw.dispDone
	close(fw.stopCh)
	fw.mu.Unlock()

	activeFgWatcher.CompareAndSwap(fw, nil)
	if tid != 0 {
		procPostThreadMessageW.Call(uintptr(tid), wmQuit, 0, 0)
	}
	<-done
	<-dispDone
}
