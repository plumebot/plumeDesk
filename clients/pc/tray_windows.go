//go:build windows

package main

import (
	"runtime"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"
)

const (
	wmClose       = 0x0010
	wmDestroy     = 0x0002
	wmCommand     = 0x0111
	wmLButtonUp   = 0x0202
	wmLButtonDbl  = 0x0203
	wmRButtonUp   = 0x0205
	wmTrayIconMsg = 0x8001

	nimAdd    = 0x00000000
	nimDelete = 0x00000002
	nifMsg    = 0x00000001
	nifIcon   = 0x00000002
	nifTip    = 0x00000004

	mfString     = 0x00000000
	tpmBottomAln = 0x0020
	tpmLeftAlign = 0x0000

	menuIDShow = 1001
	menuIDExit = 1002
	idiApp     = 32512
)

// notifyIconDataW matches Win32 NOTIFYICONDATAW (V1, 168 bytes on amd64).
type notifyIconDataW struct {
	CbSize           uint32
	HWnd             syscall.Handle
	UID              uint32
	UFlags           uint32
	UCallbackMessage uint32
	HIcon            syscall.Handle
	SzTip            [64]uint16
}

type wndClassExW struct {
	CbSize        uint32
	Style         uint32
	LpfnWndProc   uintptr
	CbClsExtra    int32
	CbWndExtra    int32
	HInstance     syscall.Handle
	HIcon         syscall.Handle
	HCursor       syscall.Handle
	HbrBackground syscall.Handle
	LpszMenuName  *uint16
	LpszClassName *uint16
	HIconSm       syscall.Handle
}

type winMsg struct {
	HWnd    syscall.Handle
	Message uint32
	WParam  uintptr
	LParam  uintptr
	Time    uint32
	Pt      struct{ X, Y int32 }
}

var (
	modUser32                 = syscall.NewLazyDLL("user32.dll")
	modKernel32               = syscall.NewLazyDLL("kernel32.dll")
	procGetModuleHandleW      = modKernel32.NewProc("GetModuleHandleW")
	procRegisterClassExW      = modUser32.NewProc("RegisterClassExW")
	procRegisterWindowMsgW    = modUser32.NewProc("RegisterWindowMessageW")
	procCreateWindowExW       = modUser32.NewProc("CreateWindowExW")
	procDestroyWindow         = modUser32.NewProc("DestroyWindow")
	procDefWindowProcW        = modUser32.NewProc("DefWindowProcW")
	procGetMessageW           = modUser32.NewProc("GetMessageW")
	procTranslateMessage      = modUser32.NewProc("TranslateMessage")
	procDispatchMessageW      = modUser32.NewProc("DispatchMessageW")
	procPostQuitMessage       = modUser32.NewProc("PostQuitMessage")
	procPostMessageW          = modUser32.NewProc("PostMessageW")
	procLoadIconW             = modUser32.NewProc("LoadIconW")
	procCreatePopupMenu       = modUser32.NewProc("CreatePopupMenu")
	procAppendMenuW           = modUser32.NewProc("AppendMenuW")
	procTrackPopupMenu        = modUser32.NewProc("TrackPopupMenu")
	procDestroyMenu           = modUser32.NewProc("DestroyMenu")
	procGetCursorPos          = modUser32.NewProc("GetCursorPos")
	procSetForegroundWindow   = modUser32.NewProc("SetForegroundWindow")
	procShellNotifyIconW      = modShell32.NewProc("Shell_NotifyIconW")
	activeTray                atomic.Pointer[trayController]
	trayWndProcCallback       = syscall.NewCallback(trayWndProc)
	msgTaskbarCreated         uint32
	registerTaskbarMsgOnce    sync.Once
)

func getTaskbarCreatedMsg() uint32 {
	registerTaskbarMsgOnce.Do(func() {
		name, err := syscall.UTF16PtrFromString("TaskbarCreated")
		if err == nil {
			r, _, _ := procRegisterWindowMsgW.Call(uintptr(unsafe.Pointer(name)))
			msgTaskbarCreated = uint32(r)
		}
	})
	return msgTaskbarCreated
}

type trayController struct {
	mu     sync.Mutex
	hwnd   syscall.Handle
	closed bool
	nid    notifyIconDataW
	done   chan struct{}
	onShow func()
	onExit func()
}

func (t *trayController) addIcon(hwnd syscall.Handle) {
	icon, _, _ := procLoadIconW.Call(0, idiApp)
	nid := notifyIconDataW{
		CbSize:           uint32(unsafe.Sizeof(notifyIconDataW{})),
		HWnd:             hwnd,
		UID:              1,
		UFlags:           nifMsg | nifIcon | nifTip,
		UCallbackMessage: wmTrayIconMsg,
		HIcon:            syscall.Handle(icon),
	}
	t.mu.Lock()
	copy(nid.SzTip[:], t.nid.SzTip[:])
	nid.SzTip[len(nid.SzTip)-1] = 0
	t.nid = nid
	t.mu.Unlock()
	procShellNotifyIconW.Call(nimAdd, uintptr(unsafe.Pointer(&nid)))
}

func trayWndProc(hwnd syscall.Handle, msg uint32, wParam, lParam uintptr) uintptr {
	tc := activeTray.Load()
	if tbMsg := getTaskbarCreatedMsg(); tbMsg != 0 && msg == tbMsg && tc != nil {
		tc.addIcon(hwnd)
		return 0
	}
	switch msg {
	case wmTrayIconMsg:
		switch uint32(lParam) {
		case wmLButtonUp, wmLButtonDbl:
			if tc != nil && tc.onShow != nil {
				go tc.onShow()
			}
		case wmRButtonUp:
			showTrayMenu(hwnd)
		}
		return 0
	case wmCommand:
		switch uint32(wParam & 0xFFFF) {
		case menuIDShow:
			if tc != nil && tc.onShow != nil {
				go tc.onShow()
			}
		case menuIDExit:
			if tc != nil && tc.onExit != nil {
				go tc.onExit()
			}
		}
		return 0
	case wmClose:
		procDestroyWindow.Call(uintptr(hwnd))
		return 0
	case wmDestroy:
		procPostQuitMessage.Call(0)
		return 0
	}
	r, _, _ := procDefWindowProcW.Call(uintptr(hwnd), uintptr(msg), wParam, lParam)
	return r
}

func showTrayMenu(hwnd syscall.Handle) {
	menu, _, _ := procCreatePopupMenu.Call()
	if menu == 0 {
		return
	}
	defer procDestroyMenu.Call(menu)

	showTxt, _ := syscall.UTF16PtrFromString("显示 PlumeDesk")
	exitTxt, _ := syscall.UTF16PtrFromString("退出")
	procAppendMenuW.Call(menu, mfString, menuIDShow, uintptr(unsafe.Pointer(showTxt)))
	procAppendMenuW.Call(menu, mfString, menuIDExit, uintptr(unsafe.Pointer(exitTxt)))

	var pt struct{ X, Y int32 }
	procGetCursorPos.Call(uintptr(unsafe.Pointer(&pt)))
	procSetForegroundWindow.Call(uintptr(hwnd))
	procTrackPopupMenu.Call(menu, tpmBottomAln|tpmLeftAlign, uintptr(pt.X), uintptr(pt.Y), 0, uintptr(hwnd), 0)
	// MSDN KB135788: ensure menu dismisses properly on focus loss.
	procPostMessageW.Call(uintptr(hwnd), 0, 0, 0)
}

func startTrayIcon(tip string, onShow, onExit func()) *trayController {
	tc := &trayController{
		onShow: onShow,
		onExit: onExit,
		done:   make(chan struct{}),
	}
	if u16, err := syscall.UTF16FromString(tip); err == nil {
		copy(tc.nid.SzTip[:len(tc.nid.SzTip)-1], u16)
		tc.nid.SzTip[len(tc.nid.SzTip)-1] = 0
	}
	activeTray.Store(tc)

	go func() {
		defer close(tc.done)
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()

		_ = getTaskbarCreatedMsg()
		hInst, _, _ := procGetModuleHandleW.Call(0)
		className, _ := syscall.UTF16PtrFromString("PlumeDeskTrayClass")
		wc := wndClassExW{
			CbSize:        uint32(unsafe.Sizeof(wndClassExW{})),
			LpfnWndProc:   trayWndProcCallback,
			HInstance:     syscall.Handle(hInst),
			LpszClassName: className,
		}
		procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc)))

		hwnd, _, _ := procCreateWindowExW.Call(
			0,
			uintptr(unsafe.Pointer(className)),
			0,
			0,
			0, 0, 0, 0,
			0, 0, hInst, 0,
		)
		if hwnd == 0 {
			return
		}

		tc.mu.Lock()
		if tc.closed {
			tc.mu.Unlock()
			procDestroyWindow.Call(hwnd)
			return
		}
		tc.hwnd = syscall.Handle(hwnd)
		tc.mu.Unlock()

		tc.addIcon(syscall.Handle(hwnd))

		var m winMsg
		for {
			ret, _, _ := procGetMessageW.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0)
			if int32(ret) <= 0 {
				break
			}
			procTranslateMessage.Call(uintptr(unsafe.Pointer(&m)))
			procDispatchMessageW.Call(uintptr(unsafe.Pointer(&m)))
		}
		tc.mu.Lock()
		nid := tc.nid
		tc.hwnd = 0
		tc.mu.Unlock()
		procShellNotifyIconW.Call(nimDelete, uintptr(unsafe.Pointer(&nid)))
	}()
	return tc
}

func (t *trayController) Stop() {
	if t == nil {
		return
	}
	t.mu.Lock()
	if t.closed {
		done := t.done
		t.mu.Unlock()
		select {
		case <-done:
		case <-time.After(1 * time.Second):
		}
		return
	}
	t.closed = true
	hwnd := t.hwnd
	done := t.done
	t.mu.Unlock()

	activeTray.CompareAndSwap(t, nil)
	if hwnd != 0 {
		procPostMessageW.Call(uintptr(hwnd), wmClose, 0, 0)
	}
	select {
	case <-done:
	case <-time.After(1 * time.Second):
	}
}
