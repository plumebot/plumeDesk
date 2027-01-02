//go:build windows

package host

import (
	"runtime"
	"sync"
	"time"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	user32                  = windows.NewLazySystemDLL("user32.dll")
	procSendInput           = user32.NewProc("SendInput")
	procMapVKeyW            = user32.NewProc("MapVirtualKeyW")
	procGetSystemMetrics    = user32.NewProc("GetSystemMetrics")
	procSetDPIAwarenessCtx  = user32.NewProc("SetProcessDpiAwarenessContext")
	procSetProcessDPIAware  = user32.NewProc("SetProcessDPIAware")
	shcore                  = windows.NewLazySystemDLL("shcore.dll")
	procSetProcessDpiAware  = shcore.NewProc("SetProcessDpiAwareness")
	procOpenClip            = user32.NewProc("OpenClipboard")
	procCloseClip           = user32.NewProc("CloseClipboard")
	procEmptyClip           = user32.NewProc("EmptyClipboard")
	procGetClipData         = user32.NewProc("GetClipboardData")
	procSetClipData         = user32.NewProc("SetClipboardData")

	kernel32         = windows.NewLazySystemDLL("kernel32.dll")
	procGlobalAlloc  = kernel32.NewProc("GlobalAlloc")
	procGlobalLock   = kernel32.NewProc("GlobalLock")
	procGlobalUnlock = kernel32.NewProc("GlobalUnlock")
	procGlobalSize   = kernel32.NewProc("GlobalSize")
	procGlobalFree   = kernel32.NewProc("GlobalFree")
	procRtlMoveMem   = kernel32.NewProc("RtlMoveMemory")
)

const (
	inputMouse    = 0
	inputKeyboard = 1

	mouseEventMove        = 0x0001
	mouseEventLeftDown    = 0x0002
	mouseEventLeftUp      = 0x0004
	mouseEventRightDown   = 0x0008
	mouseEventRightUp     = 0x0010
	mouseEventMiddleDown  = 0x0020
	mouseEventMiddleUp    = 0x0040
	mouseEventWheel       = 0x0800
	mouseEventHWheel      = 0x1000
	mouseEventVirtualDesk = 0x4000
	mouseEventAbsolute    = 0x8000

	keyEventExtendedKey = 0x0001
	keyEventKeyUp       = 0x0002
	keyEventUnicode     = 0x0004

	cfUnicodeText = 13
	gmemMoveable  = 0x0002

	smXVirtualScreen  = 76
	smYVirtualScreen  = 77
	smCXVirtualScreen = 78
	smCYVirtualScreen = 79
	smCMonitors       = 80
)

// SetProcessDPIAware enables per-monitor DPI awareness (v2) so coordinates match physical pixels
// and returns the active awareness mode string for diagnostics.
func SetProcessDPIAware() string {
	if procSetDPIAwarenessCtx.Find() == nil {
		// DPI_AWARENESS_CONTEXT_PER_MONITOR_AWARE_V2 = (DPI_AWARENESS_CONTEXT)-4
		ctx := ^uintptr(3)
		if r, _, _ := procSetDPIAwarenessCtx.Call(ctx); r != 0 {
			return "per-monitor-v2"
		}
	}
	if procSetProcessDpiAware.Find() == nil {
		// PROCESS_PER_MONITOR_DPI_AWARE = 2
		if r, _, _ := procSetProcessDpiAware.Call(2); r == 0 {
			return "per-monitor"
		}
	}
	if procSetProcessDPIAware.Find() == nil {
		if r, _, _ := procSetProcessDPIAware.Call(); r != 0 {
			return "system"
		}
	}
	return "unaware"
}

// VirtualScreenInfo returns the Win32 virtual desktop bounds and monitor count (SM_CMONITORS).
func VirtualScreenInfo() (vx, vy, vw, vh, monCount int) {
	vx = getSystemMetric(smXVirtualScreen)
	vy = getSystemMetric(smYVirtualScreen)
	vw = getSystemMetric(smCXVirtualScreen)
	vh = getSystemMetric(smCYVirtualScreen)
	monCount = getSystemMetric(smCMonitors)
	return
}

func resolveEffectiveMonCount(reportedMonCount, sysMonCount int) int {
	if sysMonCount > 1 {
		return sysMonCount
	}
	if sysMonCount == 1 {
		return 1
	}
	return reportedMonCount
}

// On amd64 Windows, INPUT is 40 bytes (4-byte type + 4-byte pad + 32-byte union).
type mouseInput struct {
	dx          int32
	dy          int32
	mouseData   uint32
	dwFlags     uint32
	time        uint32
	dwExtraInfo uintptr
}

type keybdInput struct {
	wVk         uint16
	wScan       uint16
	dwFlags     uint32
	time        uint32
	dwExtraInfo uintptr
	_pad        [8]byte
}

type rawInput struct {
	inputType uint32
	_pad      uint32
	data      [32]byte
}

func getSystemMetric(index int) int {
	r, _, _ := procGetSystemMetrics.Call(uintptr(index))
	return int(int32(r))
}

func sendRawDirect(in rawInput) uintptr {
	r, _, _ := procSendInput.Call(1, uintptr(unsafe.Pointer(&in)), unsafe.Sizeof(in))
	return r
}

// InputInjector injects mouse/keyboard events via Win32 SendInput on a dedicated OS-locked thread
// that follows the active input desktop (Default / Winlogon / UAC).
type InputInjector struct {
	mu        sync.Mutex
	pressed   map[string]KeyInfo
	buttons   [3]bool
	monLeft   int
	monTop    int
	monWidth  int
	monHeight int
	monCount  int

	cmdCh    chan rawInput
	closeCh  chan struct{}
	doneCh   chan struct{}
	closeOnce sync.Once
	startOnce sync.Once
}

func NewInputInjector() *InputInjector {
	return &InputInjector{
		pressed: make(map[string]KeyInfo),
		cmdCh:   make(chan rawInput, 256),
		closeCh: make(chan struct{}),
		doneCh:  make(chan struct{}),
	}
}

func (i *InputInjector) ensureWorker() {
	i.startOnce.Do(func() {
		go i.workerLoop()
	})
}

func (i *InputInjector) workerLoop() {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	defer close(i.doneCh)

	var lastSync time.Time
	_ = SyncInputDesktopIfChanged()
	lastSync = time.Now()

	for {
		select {
		case <-i.closeCh:
			return
		case in := <-i.cmdCh:
			if time.Since(lastSync) >= 150*time.Millisecond {
				_ = SyncInputDesktopIfChanged()
				lastSync = time.Now()
			}
			if sendRawDirect(in) == 0 {
				_ = SyncInputDesktopIfChanged()
				lastSync = time.Now()
				_ = sendRawDirect(in)
			}
		}
	}
}

func (i *InputInjector) sendRaw(in rawInput) {
	i.ensureWorker()
	select {
	case <-i.closeCh:
		return
	default:
	}
	select {
	case i.cmdCh <- in:
	case <-i.closeCh:
	}
}

func (i *InputInjector) sendMouse(mi mouseInput) {
	var in rawInput
	in.inputType = inputMouse
	*(*mouseInput)(unsafe.Pointer(&in.data[0])) = mi
	i.sendRaw(in)
}

func (i *InputInjector) sendKeybd(ki keybdInput) {
	var in rawInput
	in.inputType = inputKeyboard
	*(*keybdInput)(unsafe.Pointer(&in.data[0])) = ki
	i.sendRaw(in)
}

// Close shuts down the dedicated input thread.
func (i *InputInjector) Close() {
	i.closeOnce.Do(func() {
		close(i.closeCh)
		i.startOnce.Do(func() {
			close(i.doneCh)
		})
		<-i.doneCh
	})
}

// SetMonitorRect sets the physical desktop bounds and attached monitor count for the captured monitor.
func (i *InputInjector) SetMonitorRect(left, top, width, height, count int) {
	i.mu.Lock()
	i.monLeft = left
	i.monTop = top
	i.monWidth = width
	i.monHeight = height
	i.monCount = count
	i.mu.Unlock()
}

func mapNormToVirtualDesktop(xNorm, yNorm uint16, ml, mt, mw, mh, vx, vy, vw, vh, monCount int) (int32, int32) {
	if monCount == 1 || mw <= 1 || mh <= 1 || vw <= 1 || vh <= 1 {
		return int32(xNorm), int32(yNorm)
	}
	px := float64(ml) + (float64(xNorm)/65535.0)*float64(mw-1)
	py := float64(mt) + (float64(yNorm)/65535.0)*float64(mh-1)
	nx := ((px - float64(vx)) / float64(vw-1)) * 65535.0
	ny := ((py - float64(vy)) / float64(vh-1)) * 65535.0
	if nx < 0 {
		nx = 0
	} else if nx > 65535 {
		nx = 65535
	}
	if ny < 0 {
		ny = 0
	} else if ny > 65535 {
		ny = 65535
	}
	return int32(nx + 0.5), int32(ny + 0.5)
}

func mapScreenToMonitorNorm(screenX, screenY int32, ml, mt, mw, mh, vx, vy, vw, vh, monCount int) (uint16, uint16, bool) {
	originX, originY, spanW, spanH := ml, mt, mw, mh
	if monCount == 1 && vw > 1 && vh > 1 {
		originX, originY, spanW, spanH = vx, vy, vw, vh
	}
	if spanW <= 1 || spanH <= 1 {
		return 0, 0, false
	}
	sx := int(screenX)
	sy := int(screenY)
	inside := sx >= originX && sx < originX+spanW && sy >= originY && sy < originY+spanH
	nx := (float64(sx-originX) / float64(spanW-1)) * 65535.0
	ny := (float64(sy-originY) / float64(spanH-1)) * 65535.0
	if nx < 0 {
		nx = 0
	} else if nx > 65535 {
		nx = 65535
	}
	if ny < 0 {
		ny = 0
	} else if ny > 65535 {
		ny = 65535
	}
	return uint16(nx + 0.5), uint16(ny + 0.5), inside
}

// ScreenToMonitorNorm converts physical screen coordinates into normalized [0..65535] coordinates
// relative to the currently captured monitor. The bool indicates whether the point lies inside it.
func (i *InputInjector) ScreenToMonitorNorm(screenX, screenY int32) (uint16, uint16, bool) {
	i.mu.Lock()
	ml, mt, mw, mh, mc := i.monLeft, i.monTop, i.monWidth, i.monHeight, i.monCount
	i.mu.Unlock()

	vx := getSystemMetric(smXVirtualScreen)
	vy := getSystemMetric(smYVirtualScreen)
	vw := getSystemMetric(smCXVirtualScreen)
	vh := getSystemMetric(smCYVirtualScreen)
	effCount := resolveEffectiveMonCount(mc, getSystemMetric(smCMonitors))
	return mapScreenToMonitorNorm(screenX, screenY, ml, mt, mw, mh, vx, vy, vw, vh, effCount)
}

func (i *InputInjector) MoveAbs(xNorm, yNorm uint16) {
	i.mu.Lock()
	ml, mt, mw, mh, mc := i.monLeft, i.monTop, i.monWidth, i.monHeight, i.monCount
	i.mu.Unlock()

	vx := getSystemMetric(smXVirtualScreen)
	vy := getSystemMetric(smYVirtualScreen)
	vw := getSystemMetric(smCXVirtualScreen)
	vh := getSystemMetric(smCYVirtualScreen)
	effCount := resolveEffectiveMonCount(mc, getSystemMetric(smCMonitors))
	dx, dy := mapNormToVirtualDesktop(xNorm, yNorm, ml, mt, mw, mh, vx, vy, vw, vh, effCount)

	i.sendMouse(mouseInput{
		dx:      dx,
		dy:      dy,
		dwFlags: mouseEventMove | mouseEventAbsolute | mouseEventVirtualDesk,
	})
}

func (i *InputInjector) MoveRel(dx, dy int16) {
	i.sendMouse(mouseInput{
		dx:      int32(dx),
		dy:      int32(dy),
		dwFlags: mouseEventMove,
	})
}

func (i *InputInjector) Wheel(dx, dy int16) {
	if dy != 0 {
		i.sendMouse(mouseInput{
			mouseData: uint32(int32(dy)),
			dwFlags:   mouseEventWheel,
		})
	}
	if dx != 0 {
		i.sendMouse(mouseInput{
			mouseData: uint32(int32(dx)),
			dwFlags:   mouseEventHWheel,
		})
	}
}

func (i *InputInjector) MouseButton(button int, down bool, x, y *uint16) {
	if x != nil && y != nil {
		i.MoveAbs(*x, *y)
	}
	var flag uint32
	switch button {
	case 0:
		if down {
			flag = mouseEventLeftDown
		} else {
			flag = mouseEventLeftUp
		}
	case 1:
		if down {
			flag = mouseEventMiddleDown
		} else {
			flag = mouseEventMiddleUp
		}
	case 2:
		if down {
			flag = mouseEventRightDown
		} else {
			flag = mouseEventRightUp
		}
	default:
		return
	}
	i.mu.Lock()
	i.buttons[button] = down
	i.mu.Unlock()
	i.sendMouse(mouseInput{dwFlags: flag})
}

func (i *InputInjector) Key(code string, down bool) {
	ki, ok := LookupVK(code)
	if !ok {
		return
	}
	i.mu.Lock()
	if down {
		i.pressed[code] = ki
	} else {
		delete(i.pressed, code)
	}
	i.mu.Unlock()

	i.sendVK(ki, down)
}

func (i *InputInjector) sendVK(ki KeyInfo, down bool) {
	scan, _, _ := procMapVKeyW.Call(uintptr(ki.VK), 0)
	flags := uint32(0)
	if ki.Extended {
		flags |= keyEventExtendedKey
	}
	if !down {
		flags |= keyEventKeyUp
	}
	i.sendKeybd(keybdInput{
		wVk:     ki.VK,
		wScan:   uint16(scan),
		dwFlags: flags,
	})
}

const maxTypeTextRunes = 4096

// TypeText injects arbitrary Unicode text (handy for mobile soft keyboards and unlock secrets).
func (i *InputInjector) TypeText(text string) {
	runes := []rune(text)
	if len(runes) > maxTypeTextRunes {
		runes = runes[:maxTypeTextRunes]
	}
	for _, u := range utf16.Encode(runes) {
		i.sendKeybd(keybdInput{wScan: u, dwFlags: keyEventUnicode})
		i.sendKeybd(keybdInput{wScan: u, dwFlags: keyEventUnicode | keyEventKeyUp})
	}
}

// TypeTextBytes injects Unicode text from a byte slice so callers can immediately zero sensitive memory.
func (i *InputInjector) TypeTextBytes(secret []byte) {
	if len(secret) == 0 {
		return
	}
	runes := []rune(string(secret))
	if len(runes) > maxTypeTextRunes {
		runes = runes[:maxTypeTextRunes]
	}
	for _, u := range utf16.Encode(runes) {
		i.sendKeybd(keybdInput{wScan: u, dwFlags: keyEventUnicode})
		i.sendKeybd(keybdInput{wScan: u, dwFlags: keyEventUnicode | keyEventKeyUp})
	}
	for idx := range runes {
		runes[idx] = 0
	}
}

// IsCtrlAltDown reports whether either Ctrl and either Alt modifier are currently pressed.
func (i *InputInjector) IsCtrlAltDown() bool {
	i.mu.Lock()
	defer i.mu.Unlock()
	_, lCtrl := i.pressed["ControlLeft"]
	_, rCtrl := i.pressed["ControlRight"]
	_, lAlt := i.pressed["AltLeft"]
	_, rAlt := i.pressed["AltRight"]
	return (lCtrl || rCtrl) && (lAlt || rAlt)
}

// ReleaseAllKeys releases any keys or mouse buttons still held down on disconnect.
func (i *InputInjector) ReleaseAllKeys() {
	i.mu.Lock()
	keys := make([]KeyInfo, 0, len(i.pressed))
	for _, k := range i.pressed {
		keys = append(keys, k)
	}
	i.pressed = make(map[string]KeyInfo)
	btns := i.buttons
	i.buttons = [3]bool{}
	i.mu.Unlock()

	for _, k := range keys {
		i.sendVK(k, false)
	}
	if btns[0] {
		i.sendMouse(mouseInput{dwFlags: mouseEventLeftUp})
	}
	if btns[1] {
		i.sendMouse(mouseInput{dwFlags: mouseEventMiddleUp})
	}
	if btns[2] {
		i.sendMouse(mouseInput{dwFlags: mouseEventRightUp})
	}
}
