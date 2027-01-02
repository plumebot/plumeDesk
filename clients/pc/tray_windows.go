//go:build windows

package main

import (
	"encoding/binary"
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
	wmCancelMode  = 0x001F
	wmCommand     = 0x0111
	wmLButtonUp   = 0x0202
	wmLButtonDbl  = 0x0203
	wmRButtonUp   = 0x0205
	wmTrayIconMsg = 0x8001

	nimAdd    = 0x00000000
	nimModify = 0x00000001
	nimDelete = 0x00000002
	nifMsg    = 0x00000001
	nifIcon   = 0x00000002
	nifTip    = 0x00000004

	mfString      = 0x00000000
	mfGrayed      = 0x00000001
	mfDisabled    = 0x00000002
	mfChecked     = 0x00000008
	mfSeparator   = 0x00000800
	tpmBottomAln  = 0x0020
	tpmLeftAlign  = 0x0000
	tpmRightBtn   = 0x0002

	imageIcon      = 1
	lrDefaultColor = 0x00000000
	smCxSmIcon     = 49
	smCySmIcon     = 50
	iconResIDMain  = 3 // Wails v2 winc.AppIconID
	iconResIDAlt   = 1

	menuIDShow          = 1001
	menuIDToggleHost    = 1002
	menuIDToggleService = 1003
	menuIDToggleAutoRun = 1004
	menuIDCheckUpdate   = 1005
	menuIDSettings      = 1006
	menuIDExit          = 1007
	idiApp              = 32512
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

type trayMenuState struct {
	Version          string
	WindowVisible    bool
	HostRunning      bool
	ServiceInstalled bool
	ServiceRunning   bool
	AutoStartEnabled bool
}

type trayCallbacks struct {
	OnShow          func()
	OnHide          func()
	OnToggleHost    func()
	OnToggleService func()
	OnToggleAutoRun func()
	OnCheckUpdate   func()
	OnOpenSettings  func()
	OnExit          func()
	GetState        func() trayMenuState
}

var (
	modUser32                  = syscall.NewLazyDLL("user32.dll")
	modKernel32                = syscall.NewLazyDLL("kernel32.dll")
	procGetModuleHandleW       = modKernel32.NewProc("GetModuleHandleW")
	procRegisterClassExW       = modUser32.NewProc("RegisterClassExW")
	procRegisterWindowMsgW     = modUser32.NewProc("RegisterWindowMessageW")
	procCreateWindowExW        = modUser32.NewProc("CreateWindowExW")
	procDestroyWindow          = modUser32.NewProc("DestroyWindow")
	procDefWindowProcW         = modUser32.NewProc("DefWindowProcW")
	procGetMessageW            = modUser32.NewProc("GetMessageW")
	procTranslateMessage       = modUser32.NewProc("TranslateMessage")
	procDispatchMessageW       = modUser32.NewProc("DispatchMessageW")
	procPostQuitMessage        = modUser32.NewProc("PostQuitMessage")
	procPostMessageW           = modUser32.NewProc("PostMessageW")
	procLoadIconW              = modUser32.NewProc("LoadIconW")
	procLoadImageW             = modUser32.NewProc("LoadImageW")
	procCreateIconFromResEx    = modUser32.NewProc("CreateIconFromResourceEx")
	procDestroyIcon            = modUser32.NewProc("DestroyIcon")
	procGetSystemMetrics       = modUser32.NewProc("GetSystemMetrics")
	procCreatePopupMenu        = modUser32.NewProc("CreatePopupMenu")
	procAppendMenuW            = modUser32.NewProc("AppendMenuW")
	procTrackPopupMenu         = modUser32.NewProc("TrackPopupMenu")
	procDestroyMenu            = modUser32.NewProc("DestroyMenu")
	procGetCursorPos           = modUser32.NewProc("GetCursorPos")
	procSetForegroundWindow    = modUser32.NewProc("SetForegroundWindow")
	procShellNotifyIconW       = modShell32.NewProc("Shell_NotifyIconW")
	activeTray                 atomic.Pointer[trayController]
	trayWndProcCallback        = syscall.NewCallback(trayWndProc)
	msgTaskbarCreated          uint32
	registerTaskbarMsgOnce     sync.Once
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

func loadIconFromICOBytes(ico []byte, wantSize int) syscall.Handle {
	if len(ico) < 22 || binary.LittleEndian.Uint16(ico[0:2]) != 0 || binary.LittleEndian.Uint16(ico[2:4]) != 1 {
		return 0
	}
	count := int(binary.LittleEndian.Uint16(ico[4:6]))
	if count <= 0 || len(ico) < 6+16*count {
		return 0
	}
	bestOff, bestLen, bestDiff := 0, 0, 9999
	for i := 0; i < count; i++ {
		base := 6 + i*16
		w := int(ico[base])
		if w == 0 {
			w = 256
		}
		bytesInRes := int(binary.LittleEndian.Uint32(ico[base+8 : base+12]))
		imgOff := int(binary.LittleEndian.Uint32(ico[base+12 : base+16]))
		if imgOff < 0 || bytesInRes <= 0 || imgOff+bytesInRes > len(ico) {
			continue
		}
		diff := w - wantSize
		if diff < 0 {
			diff = -diff
		}
		// Prefer exact or slightly larger over smaller.
		if w < wantSize {
			diff += 100
		}
		if diff < bestDiff {
			bestDiff = diff
			bestOff = imgOff
			bestLen = bytesInRes
		}
	}
	if bestLen <= 0 {
		return 0
	}
	res := ico[bestOff : bestOff+bestLen]
	h, _, _ := procCreateIconFromResEx.Call(
		uintptr(unsafe.Pointer(&res[0])),
		uintptr(len(res)),
		1, // fIcon = TRUE
		0x00030000,
		uintptr(wantSize),
		uintptr(wantSize),
		lrDefaultColor,
	)
	return syscall.Handle(h)
}

func loadTrayIconHandle() (syscall.Handle, bool) {
	cx, _, _ := procGetSystemMetrics.Call(smCxSmIcon)
	cy, _, _ := procGetSystemMetrics.Call(smCySmIcon)
	if cx == 0 {
		cx = 32
	}
	if cy == 0 {
		cy = 32
	}
	hInst, _, _ := procGetModuleHandleW.Call(0)
	if hInst != 0 {
		for _, id := range []uintptr{iconResIDMain, iconResIDAlt} {
			h, _, _ := procLoadImageW.Call(hInst, id, imageIcon, cx, cy, lrDefaultColor)
			if h != 0 {
				return syscall.Handle(h), true
			}
		}
	}
	if h := loadIconFromICOBytes(embeddedAppIconICO, int(cx)); h != 0 {
		return h, true
	}
	h, _, _ := procLoadIconW.Call(0, idiApp)
	return syscall.Handle(h), false
}

type trayController struct {
	mu      sync.Mutex
	hwnd    syscall.Handle
	icon    syscall.Handle
	ownIcon bool
	closed  bool
	deleted bool
	nid     notifyIconDataW
	done    chan struct{}
	cb      trayCallbacks
}

func (t *trayController) addIcon(hwnd syscall.Handle) {
	icon, own := loadTrayIconHandle()
	t.mu.Lock()
	if t.ownIcon && t.icon != 0 && t.icon != icon {
		procDestroyIcon.Call(uintptr(t.icon))
	}
	t.icon = icon
	t.ownIcon = own
	t.deleted = false
	nid := notifyIconDataW{
		CbSize:           uint32(unsafe.Sizeof(notifyIconDataW{})),
		HWnd:             hwnd,
		UID:              1,
		UFlags:           nifMsg | nifIcon | nifTip,
		UCallbackMessage: wmTrayIconMsg,
		HIcon:            icon,
	}
	copy(nid.SzTip[:], t.nid.SzTip[:])
	nid.SzTip[len(nid.SzTip)-1] = 0
	t.nid = nid
	t.mu.Unlock()
	procShellNotifyIconW.Call(nimAdd, uintptr(unsafe.Pointer(&nid)))
}

func (t *trayController) deleteIcon() {
	if t == nil {
		return
	}
	t.mu.Lock()
	if t.deleted || t.nid.HWnd == 0 {
		t.mu.Unlock()
		return
	}
	t.deleted = true
	nid := t.nid
	icon := t.icon
	own := t.ownIcon
	t.hwnd = 0
	t.icon = 0
	t.ownIcon = false
	t.mu.Unlock()
	procShellNotifyIconW.Call(nimDelete, uintptr(unsafe.Pointer(&nid)))
	if own && icon != 0 {
		procDestroyIcon.Call(uintptr(icon))
	}
}

func (t *trayController) UpdateTooltip(tip string) {
	if t == nil {
		return
	}
	t.mu.Lock()
	if t.closed {
		t.mu.Unlock()
		return
	}
	for i := range t.nid.SzTip {
		t.nid.SzTip[i] = 0
	}
	if u16, err := syscall.UTF16FromString(tip); err == nil {
		copy(t.nid.SzTip[:len(t.nid.SzTip)-1], u16)
		t.nid.SzTip[len(t.nid.SzTip)-1] = 0
	}
	if t.hwnd == 0 {
		t.mu.Unlock()
		return
	}
	nid := t.nid
	nid.UFlags = nifTip
	t.mu.Unlock()
	procShellNotifyIconW.Call(nimModify, uintptr(unsafe.Pointer(&nid)))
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
			if tc != nil && tc.cb.OnShow != nil {
				go tc.cb.OnShow()
			}
		case wmRButtonUp:
			showTrayMenu(hwnd, tc)
		}
		return 0
	case wmCommand:
		if tc == nil {
			return 0
		}
		switch uint32(wParam & 0xFFFF) {
		case menuIDShow:
			if tc.cb.GetState != nil && tc.cb.GetState().WindowVisible && tc.cb.OnHide != nil {
				go tc.cb.OnHide()
			} else if tc.cb.OnShow != nil {
				go tc.cb.OnShow()
			}
		case menuIDToggleHost:
			if tc.cb.OnToggleHost != nil {
				go tc.cb.OnToggleHost()
			}
		case menuIDToggleService:
			if tc.cb.OnToggleService != nil {
				go tc.cb.OnToggleService()
			}
		case menuIDToggleAutoRun:
			if tc.cb.OnToggleAutoRun != nil {
				go tc.cb.OnToggleAutoRun()
			}
		case menuIDCheckUpdate:
			if tc.cb.OnCheckUpdate != nil {
				go tc.cb.OnCheckUpdate()
			}
		case menuIDSettings:
			if tc.cb.OnOpenSettings != nil {
				go tc.cb.OnOpenSettings()
			}
		case menuIDExit:
			if tc.cb.OnExit != nil {
				go tc.cb.OnExit()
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

func appendMenuItem(menu uintptr, flags uintptr, id uintptr, label string) {
	txt, _ := syscall.UTF16PtrFromString(label)
	procAppendMenuW.Call(menu, flags, id, uintptr(unsafe.Pointer(txt)))
}

func showTrayMenu(hwnd syscall.Handle, tc *trayController) {
	menu, _, _ := procCreatePopupMenu.Call()
	if menu == 0 {
		return
	}
	defer procDestroyMenu.Call(menu)

	var st trayMenuState
	if tc != nil && tc.cb.GetState != nil {
		st = tc.cb.GetState()
	}

	hostStateTxt := "被控已停止"
	if st.ServiceRunning {
		hostStateTxt = "被控运行中 (服务)"
	} else if st.HostRunning {
		hostStateTxt = "被控运行中"
	}
	verTxt := st.Version
	if verTxt == "" {
		verTxt = "dev"
	}
	appendMenuItem(menu, mfString|mfGrayed|mfDisabled, 0, "PlumeDesk v"+verTxt+" · "+hostStateTxt)
	if st.WindowVisible {
		appendMenuItem(menu, mfString, menuIDShow, "隐藏到托盘")
	} else {
		appendMenuItem(menu, mfString, menuIDShow, "显示主界面")
	}
	procAppendMenuW.Call(menu, mfSeparator, 0, 0)

	hostFlags := uintptr(mfString)
	hostLabel := "启动本机被控"
	if st.HostRunning {
		hostFlags |= mfChecked
		hostLabel = "停止本机被控"
	}
	appendMenuItem(menu, hostFlags, menuIDToggleHost, hostLabel)

	svcFlags := uintptr(mfString)
	if st.ServiceInstalled {
		svcFlags |= mfChecked
	}
	appendMenuItem(menu, svcFlags, menuIDToggleService, "无人值守服务")
	procAppendMenuW.Call(menu, mfSeparator, 0, 0)

	autoFlags := uintptr(mfString)
	if st.AutoStartEnabled {
		autoFlags |= mfChecked
	}
	appendMenuItem(menu, autoFlags, menuIDToggleAutoRun, "开机自动启动")
	appendMenuItem(menu, mfString, menuIDCheckUpdate, "检查更新")
	appendMenuItem(menu, mfString, menuIDSettings, "设置")
	procAppendMenuW.Call(menu, mfSeparator, 0, 0)
	appendMenuItem(menu, mfString, menuIDExit, "退出 PlumeDesk")

	var pt struct{ X, Y int32 }
	procGetCursorPos.Call(uintptr(unsafe.Pointer(&pt)))
	procSetForegroundWindow.Call(uintptr(hwnd))
	procTrackPopupMenu.Call(menu, tpmBottomAln|tpmLeftAlign|tpmRightBtn, uintptr(pt.X), uintptr(pt.Y), 0, uintptr(hwnd), 0)
	// MSDN KB135788: ensure menu dismisses properly on focus loss.
	procPostMessageW.Call(uintptr(hwnd), 0, 0, 0)
}

func startTrayIcon(tip string, cb trayCallbacks) *trayController {
	tc := &trayController{
		cb:   cb,
		done: make(chan struct{}),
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
		// Refresh tooltip once ready in case an update arrived before hwnd existed.
		tc.mu.Lock()
		tipNid := tc.nid
		tipNid.UFlags = nifTip
		tc.mu.Unlock()
		if tipNid.HWnd != 0 {
			procShellNotifyIconW.Call(nimModify, uintptr(unsafe.Pointer(&tipNid)))
		}

		var m winMsg
		for {
			ret, _, _ := procGetMessageW.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0)
			if int32(ret) <= 0 {
				break
			}
			procTranslateMessage.Call(uintptr(unsafe.Pointer(&m)))
			procDispatchMessageW.Call(uintptr(unsafe.Pointer(&m)))
		}
		tc.deleteIcon()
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
		t.deleteIcon()
		return
	}
	t.closed = true
	hwnd := t.hwnd
	done := t.done
	t.mu.Unlock()

	activeTray.CompareAndSwap(t, nil)
	if hwnd != 0 {
		procPostMessageW.Call(uintptr(hwnd), wmCancelMode, 0, 0)
		procPostMessageW.Call(uintptr(hwnd), wmClose, 0, 0)
	}
	select {
	case <-done:
	case <-time.After(1 * time.Second):
	}
	t.deleteIcon()
}
