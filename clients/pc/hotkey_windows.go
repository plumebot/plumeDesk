//go:build windows

package main

import (
	"runtime"
	"sync"
	"syscall"
	"unsafe"
)

const (
	whKeyboardLL = 13
	wmQuit       = 0x0012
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

var (
	procSetWindowsHookExW    = modUser32.NewProc("SetWindowsHookExW")
	procUnhookWindowsHookEx  = modUser32.NewProc("UnhookWindowsHookEx")
	procCallNextHookEx       = modUser32.NewProc("CallNextHookEx")
	procPostThreadMessageW   = modUser32.NewProc("PostThreadMessageW")
	procGetCurrentThreadId   = modKernel32.NewProc("GetCurrentThreadId")
	procGetForegroundWindow  = modUser32.NewProc("GetForegroundWindow")
	procGetWindowThreadPID   = modUser32.NewProc("GetWindowThreadProcessId")
	procGetCurrentProcessId  = modKernel32.NewProc("GetCurrentProcessId")
	activeHotkeyHook         syscall.Handle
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

func lowLevelKeyboardProc(nCode int, wParam uintptr, lParam uintptr) uintptr {
	if nCode >= 0 && lParam != 0 && isOwnWindowForeground() {
		ks := (*kbdLLHookStruct)(unsafe.Pointer(lParam))
		if ks.VkCode == vkLWin || ks.VkCode == vkRWin {
			// Swallow local Win key so the remote session can capture it.
			return 1
		}
		if ks.VkCode == vkTab && (ks.Flags&llkhfAltDown) != 0 {
			return 1
		}
	}
	r, _, _ := procCallNextHookEx.Call(uintptr(activeHotkeyHook), uintptr(nCode), wParam, lParam)
	return r
}

type hotkeyController struct {
	mu       sync.Mutex
	enabled  bool
	threadID uint32
}

func newHotkeyController() *hotkeyController {
	return &hotkeyController{}
}

func (h *hotkeyController) SetEnabled(enabled bool) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if enabled == h.enabled {
		return h.enabled
	}
	if !enabled {
		if h.threadID != 0 {
			procPostThreadMessageW.Call(uintptr(h.threadID), wmQuit, 0, 0)
			h.threadID = 0
		}
		h.enabled = false
		return false
	}

	ready := make(chan bool, 1)
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()

		tid, _, _ := procGetCurrentThreadId.Call()
		hInst, _, _ := procGetModuleHandleW.Call(0)
		hook, _, _ := procSetWindowsHookExW.Call(whKeyboardLL, globalHotkeyHookCallback, hInst, 0)
		if hook == 0 {
			ready <- false
			return
		}
		activeHotkeyHook = syscall.Handle(hook)
		h.mu.Lock()
		h.threadID = uint32(tid)
		h.enabled = true
		h.mu.Unlock()
		ready <- true

		var m winMsg
		for {
			ret, _, _ := procGetMessageW.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0)
			if int32(ret) <= 0 {
				break
			}
			procTranslateMessage.Call(uintptr(unsafe.Pointer(&m)))
			procDispatchMessageW.Call(uintptr(unsafe.Pointer(&m)))
		}
		procUnhookWindowsHookEx.Call(uintptr(activeHotkeyHook))
		activeHotkeyHook = 0
	}()
	return <-ready
}
