//go:build windows

package host

import (
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"
)

var (
	procAddClipListener     = user32.NewProc("AddClipboardFormatListener")
	procRemoveClipListener  = user32.NewProc("RemoveClipboardFormatListener")
	procGetClipSeqNum       = user32.NewProc("GetClipboardSequenceNumber")
	procRegisterClassExW    = user32.NewProc("RegisterClassExW")
	procCreateWindowExW     = user32.NewProc("CreateWindowExW")
	procDestroyWindow       = user32.NewProc("DestroyWindow")
	procDefWindowProcW      = user32.NewProc("DefWindowProcW")
	procGetMessageW         = user32.NewProc("GetMessageW")
	procTranslateMessage    = user32.NewProc("TranslateMessage")
	procDispatchMessageW    = user32.NewProc("DispatchMessageW")
	procPostMessageW        = user32.NewProc("PostMessageW")
	procPostQuitMessage     = user32.NewProc("PostQuitMessage")
	procGetModuleHandleW    = kernel32.NewProc("GetModuleHandleW")
)

const (
	wmClose           = 0x0010
	wmDestroy         = 0x0002
	wmClipboardUpdate = 0x031D
	hwndMessage            = ^uintptr(2) // (HWND)-3
	maxAutoClipBytes       = 256 * 1024
	maxClipboardBytes      = 1024 * 1024
	maxClipboardUTF16Units = 1024 * 1024
)

type wndClassExW struct {
	cbSize        uint32
	style         uint32
	lpfnWndProc   uintptr
	cbClsExtra    int32
	cbWndExtra    int32
	hInstance     uintptr
	hIcon         uintptr
	hCursor       uintptr
	hbrBackground uintptr
	lpszMenuName  *uint16
	lpszClassName *uint16
	hIconSm       uintptr
}

type winMsg struct {
	hwnd    uintptr
	message uint32
	wParam  uintptr
	lParam  uintptr
	time    uint32
	pt      winPoint
}

var (
	clipClassOnce sync.Once
	clipClassErr  bool
	clipClassName *uint16
	clipHInst     uintptr
	clipWatchers  sync.Map // hwnd uintptr -> *ClipboardWatcher
)

func clipWndProc(hwnd uintptr, msg uint32, wParam, lParam uintptr) uintptr {
	switch msg {
	case wmClipboardUpdate:
		if v, ok := clipWatchers.Load(hwnd); ok {
			v.(*ClipboardWatcher).notifyChanged()
		}
		return 0
	case wmClose:
		if procRemoveClipListener.Find() == nil {
			_, _, _ = procRemoveClipListener.Call(hwnd)
		}
		_, _, _ = procDestroyWindow.Call(hwnd)
		return 0
	case wmDestroy:
		clipWatchers.Delete(hwnd)
		_, _, _ = procPostQuitMessage.Call(0)
		return 0
	}
	ret, _, _ := procDefWindowProcW.Call(hwnd, uintptr(msg), wParam, lParam)
	return ret
}

func ensureClipWindowClass() bool {
	clipClassOnce.Do(func() {
		name, err := syscall.UTF16PtrFromString("PlumeClipWatchClass")
		if err != nil {
			clipClassErr = true
			return
		}
		clipClassName = name
		hInst, _, _ := procGetModuleHandleW.Call(0)
		clipHInst = hInst
		var wc wndClassExW
		wc.cbSize = uint32(unsafe.Sizeof(wc))
		wc.lpfnWndProc = syscall.NewCallback(clipWndProc)
		wc.hInstance = hInst
		wc.lpszClassName = name
		atom, _, _ := procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc)))
		if atom == 0 {
			clipClassErr = true
		}
	})
	return !clipClassErr
}

func openClipboardRetry() bool {
	for i := 0; i < 3; i++ {
		if r, _, _ := procOpenClip.Call(0); r != 0 {
			return true
		}
		time.Sleep(10 * time.Millisecond)
	}
	return false
}

// GetClipboardText reads UTF-16 text from the Windows clipboard.
func GetClipboardText() string {
	if !openClipboardRetry() {
		return ""
	}
	defer procCloseClip.Call()

	h, _, _ := procGetClipData.Call(cfUnicodeText)
	if h == 0 {
		return ""
	}
	byteSize, _, _ := procGlobalSize.Call(h)
	if byteSize < 2 {
		return ""
	}
	units := int(byteSize / 2)
	if units > maxClipboardUTF16Units {
		units = maxClipboardUTF16Units
	}
	ptr, _, _ := procGlobalLock.Call(h)
	if ptr == 0 {
		return ""
	}
	defer procGlobalUnlock.Call(h)

	buf := make([]uint16, units)
	_, _, _ = procRtlMoveMem.Call(
		uintptr(unsafe.Pointer(&buf[0])),
		ptr,
		uintptr(units*2),
	)
	return syscall.UTF16ToString(buf)
}

// SetClipboardText writes UTF-16 text into the Windows clipboard.
func SetClipboardText(text string) bool {
	if len(text) > maxClipboardBytes {
		return false
	}
	text = strings.ReplaceAll(text, "\x00", "")
	u16, err := syscall.UTF16FromString(text)
	if err != nil {
		return false
	}
	size := uintptr(len(u16) * 2)

	if !openClipboardRetry() {
		return false
	}
	defer procCloseClip.Call()

	procEmptyClip.Call()

	hMem, _, _ := procGlobalAlloc.Call(gmemMoveable, size)
	if hMem == 0 {
		return false
	}
	ptr, _, _ := procGlobalLock.Call(hMem)
	if ptr == 0 {
		_, _, _ = procGlobalFree.Call(hMem)
		return false
	}
	_, _, _ = procRtlMoveMem.Call(
		ptr,
		uintptr(unsafe.Pointer(&u16[0])),
		size,
	)
	procGlobalUnlock.Call(hMem)

	res, _, _ := procSetClipData.Call(cfUnicodeText, hMem)
	if res == 0 {
		_, _, _ = procGlobalFree.Call(hMem)
		return false
	}
	return true
}

// ClipboardWatcher listens for local Windows clipboard text updates with loop prevention.
type ClipboardWatcher struct {
	onChange func(string)

	mu            sync.Mutex
	closed        bool
	hwnd          uintptr
	lastText      string
	suppressUntil time.Time

	stopCh chan struct{}
	doneCh chan struct{}
}

func NewClipboardWatcher(onChange func(string)) *ClipboardWatcher {
	w := &ClipboardWatcher{
		onChange: onChange,
		lastText: GetClipboardText(),
		stopCh:   make(chan struct{}),
		doneCh:   make(chan struct{}),
	}
	go w.run()
	return w
}

// MarkRemoteSet records text written from the remote viewer to prevent echoing it back.
func (w *ClipboardWatcher) MarkRemoteSet(text string) {
	cleaned := strings.ReplaceAll(text, "\x00", "")
	w.mu.Lock()
	w.lastText = cleaned
	w.suppressUntil = time.Now().Add(1500 * time.Millisecond)
	w.mu.Unlock()
}

func (w *ClipboardWatcher) notifyChanged() {
	text := GetClipboardText()
	if text == "" || len(text) > maxAutoClipBytes {
		return
	}
	w.mu.Lock()
	if w.closed {
		w.mu.Unlock()
		return
	}
	if !w.suppressUntil.IsZero() && time.Now().Before(w.suppressUntil) {
		normNew := strings.ReplaceAll(text, "\r\n", "\n")
		normLast := strings.ReplaceAll(w.lastText, "\r\n", "\n")
		if normNew == normLast {
			w.lastText = text
			w.mu.Unlock()
			return
		}
	}
	if text == w.lastText {
		w.mu.Unlock()
		return
	}
	w.lastText = text
	cb := w.onChange
	w.mu.Unlock()

	if cb != nil {
		cb(text)
	}
}

func (w *ClipboardWatcher) run() {
	defer close(w.doneCh)

	if procAddClipListener.Find() == nil && ensureClipWindowClass() {
		runtime.LockOSThread()
		hwnd, _, _ := procCreateWindowExW.Call(
			0,
			uintptr(unsafe.Pointer(clipClassName)),
			0,
			0,
			0, 0, 0, 0,
			hwndMessage,
			0,
			clipHInst,
			0,
		)
		if hwnd != 0 {
			clipWatchers.Store(hwnd, w)
			r, _, _ := procAddClipListener.Call(hwnd)
			if r != 0 {
				w.mu.Lock()
				if w.closed {
					w.mu.Unlock()
					_, _, _ = procPostMessageW.Call(hwnd, wmClose, 0, 0)
				} else {
					w.hwnd = hwnd
					w.mu.Unlock()
				}

				var msg winMsg
				for {
					ret, _, _ := procGetMessageW.Call(uintptr(unsafe.Pointer(&msg)), 0, 0, 0)
					if int32(ret) <= 0 {
						break
					}
					_, _, _ = procTranslateMessage.Call(uintptr(unsafe.Pointer(&msg)))
					_, _, _ = procDispatchMessageW.Call(uintptr(unsafe.Pointer(&msg)))
				}
				clipWatchers.Delete(hwnd)
				runtime.UnlockOSThread()
				return
			}
			clipWatchers.Delete(hwnd)
			_, _, _ = procDestroyWindow.Call(hwnd)
		}
		runtime.UnlockOSThread()
	}

	// Fallback: lightweight sequence-number polling.
	var lastSeq uint32
	if procGetClipSeqNum.Find() == nil {
		r, _, _ := procGetClipSeqNum.Call()
		lastSeq = uint32(r)
	}
	ticker := time.NewTicker(400 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-w.stopCh:
			return
		case <-ticker.C:
			if procGetClipSeqNum.Find() != nil {
				continue
			}
			r, _, _ := procGetClipSeqNum.Call()
			seq := uint32(r)
			if seq != lastSeq {
				lastSeq = seq
				w.notifyChanged()
			}
		}
	}
}

func (w *ClipboardWatcher) Close() {
	if w == nil {
		return
	}
	w.mu.Lock()
	if w.closed {
		w.mu.Unlock()
		return
	}
	w.closed = true
	hwnd := w.hwnd
	w.hwnd = 0
	w.mu.Unlock()

	close(w.stopCh)
	if hwnd != 0 {
		_, _, _ = procPostMessageW.Call(hwnd, wmClose, 0, 0)
	}
	select {
	case <-w.doneCh:
	case <-time.After(1 * time.Second):
	}
}
