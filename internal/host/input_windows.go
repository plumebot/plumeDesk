//go:build windows

package host

import (
	"log"
	"runtime"
	"sync"
	"time"
	"unicode/utf16"
	"unicode/utf8"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	user32                      = windows.NewLazySystemDLL("user32.dll")
	procSendInput               = user32.NewProc("SendInput")
	procMapVKeyW                = user32.NewProc("MapVirtualKeyW")
	procVkKeyScanW              = user32.NewProc("VkKeyScanW")
	procGetKeyState             = user32.NewProc("GetKeyState")
	procGetSystemMetrics        = user32.NewProc("GetSystemMetrics")
	procSetDPIAwarenessCtx      = user32.NewProc("SetProcessDpiAwarenessContext")
	procSetProcessDPIAware      = user32.NewProc("SetProcessDPIAware")
	shcore                      = windows.NewLazySystemDLL("shcore.dll")
	procSetProcessDpiAware      = shcore.NewProc("SetProcessDpiAwareness")
	procOpenClip                = user32.NewProc("OpenClipboard")
	procCloseClip               = user32.NewProc("CloseClipboard")
	procEmptyClip               = user32.NewProc("EmptyClipboard")
	procGetClipData             = user32.NewProc("GetClipboardData")
	procSetClipData             = user32.NewProc("SetClipboardData")

	kernel32                    = windows.NewLazySystemDLL("kernel32.dll")
	procSetThreadExecutionState = kernel32.NewProc("SetThreadExecutionState")
	procGlobalAlloc             = kernel32.NewProc("GlobalAlloc")
	procGlobalLock              = kernel32.NewProc("GlobalLock")
	procGlobalUnlock            = kernel32.NewProc("GlobalUnlock")
	procGlobalSize              = kernel32.NewProc("GlobalSize")
	procGlobalFree              = kernel32.NewProc("GlobalFree")
	procRtlMoveMem              = kernel32.NewProc("RtlMoveMemory")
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

	vkLShift  = 0xA0
	vkCapital = 0x14

	esSystemRequired  = 0x00000001
	esDisplayRequired = 0x00000002

	cfUnicodeText = 13
	gmemMoveable  = 0x0002

	smXVirtualScreen  = 76
	smYVirtualScreen  = 77
	smCXVirtualScreen = 78
	smCYVirtualScreen = 79
	smCMonitors       = 80

	virtualScreenCacheTTL = 2 * time.Second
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

func sendRawDirect(in rawInput) (uintptr, error) {
	r, _, err := procSendInput.Call(1, uintptr(unsafe.Pointer(&in)), unsafe.Sizeof(in))
	return r, err
}

type resolvedRuneKey struct {
	vk        uint16
	needShift bool
	ok        bool
}

type resolveRunesReq struct {
	runes []rune
	done  chan []resolvedRuneKey
}

type inputCmd struct {
	raw      rawInput
	syncOnly bool
	resolve  *resolveRunesReq
	done     chan error
}

// InputInjector injects mouse/keyboard events via Win32 SendInput on a dedicated OS-locked thread
// that follows the active input desktop (Default / Winlogon / UAC).
type InputInjector struct {
	mu            sync.Mutex
	pressed       map[string]KeyInfo
	buttons       [3]bool
	monLeft       int
	monTop        int
	monWidth      int
	monHeight     int
	monCount      int
	vx            int
	vy            int
	vw            int
	vh            int
	sysMons       int
	virtValid     bool
	virtUpdatedAt time.Time

	virtualScreenFn func() (int, int, int, int, int)
	nowFn           func() time.Time

	pendMu       sync.Mutex
	pendHasAbs   bool
	pendAbsX     int32
	pendAbsY     int32
	pendHasRel   bool
	pendRelX     int32
	pendRelY     int32
	moveNotifyCh chan struct{}

	cmdCh     chan inputCmd
	closeCh   chan struct{}
	doneCh    chan struct{}
	closeOnce sync.Once
	startOnce sync.Once
}

func NewInputInjector() *InputInjector {
	return &InputInjector{
		pressed:      make(map[string]KeyInfo),
		moveNotifyCh: make(chan struct{}, 1),
		cmdCh:        make(chan inputCmd, 256),
		closeCh:      make(chan struct{}),
		doneCh:       make(chan struct{}),
	}
}

func (i *InputInjector) ensureWorker() {
	i.startOnce.Do(func() {
		go i.workerLoop()
	})
}

func (i *InputInjector) drainPendingMove() (hasAbs bool, absX, absY int32, hasRel bool, relX, relY int32) {
	i.pendMu.Lock()
	hasAbs, absX, absY = i.pendHasAbs, i.pendAbsX, i.pendAbsY
	hasRel, relX, relY = i.pendHasRel, i.pendRelX, i.pendRelY
	i.pendHasAbs = false
	i.pendHasRel = false
	i.pendRelX = 0
	i.pendRelY = 0
	i.pendMu.Unlock()
	return
}

func (i *InputInjector) workerLoop() {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	defer close(i.doneCh)

	var desk ThreadDesktopSwitcher
	defer desk.Close()
	var lastSync time.Time
	var lastErrLog time.Time
	_ = desk.Sync(true)
	lastSync = time.Now()

	sendWithRetry := func(raw rawInput) {
		if time.Since(lastSync) >= 50*time.Millisecond {
			_ = desk.Sync(false)
			lastSync = time.Now()
		}
		if r, err := sendRawDirect(raw); r == 0 {
			_ = desk.Sync(true)
			lastSync = time.Now()
			if r2, err2 := sendRawDirect(raw); r2 == 0 && time.Since(lastErrLog) >= 2*time.Second {
				lastErrLog = time.Now()
				inDesk, _ := GetInputDesktopName()
				log.Printf("[input] SendInput failed after forced desktop sync: err=%v (prev=%v) threadDesk=%q inputDesk=%q",
					err2, err, GetThreadDesktopName(), inDesk)
			}
		}
	}

	flushMoves := func() {
		hasAbs, absX, absY, hasRel, relX, relY := i.drainPendingMove()
		if hasAbs {
			var in rawInput
			in.inputType = inputMouse
			*(*mouseInput)(unsafe.Pointer(&in.data[0])) = mouseInput{
				dx:      absX,
				dy:      absY,
				dwFlags: mouseEventMove | mouseEventAbsolute | mouseEventVirtualDesk,
			}
			sendWithRetry(in)
		}
		if hasRel && (relX != 0 || relY != 0) {
			var in rawInput
			in.inputType = inputMouse
			*(*mouseInput)(unsafe.Pointer(&in.data[0])) = mouseInput{
				dx:      relX,
				dy:      relY,
				dwFlags: mouseEventMove,
			}
			sendWithRetry(in)
		}
	}

	for {
		select {
		case <-i.closeCh:
			return
		case <-i.moveNotifyCh:
			flushMoves()
		case cmd := <-i.cmdCh:
			if cmd.syncOnly {
				err := desk.Sync(true)
				lastSync = time.Now()
				if cmd.done != nil {
					cmd.done <- err
				}
				continue
			}
			if cmd.resolve != nil {
				if time.Since(lastSync) >= 50*time.Millisecond {
					_ = desk.Sync(false)
					lastSync = time.Now()
				}
				capsOn := isCapsLockOn()
				canVkScan := procVkKeyScanW.Find() == nil
				res := make([]resolvedRuneKey, len(cmd.resolve.runes))
				if canVkScan {
					for idx, r := range cmd.resolve.runes {
						if r >= 0x20 && r <= 0x7E {
							rawScan, _, _ := procVkKeyScanW.Call(uintptr(uint16(r)))
							vk, needShift, ok := resolveASCIIKeystroke(r, int16(rawScan), capsOn)
							res[idx] = resolvedRuneKey{vk: vk, needShift: needShift, ok: ok}
						}
					}
				}
				cmd.resolve.done <- res
				continue
			}
			flushMoves()
			sendWithRetry(cmd.raw)
		}
	}
}

// SyncDesktopNow forces the dedicated input thread to re-attach to the active input desktop
// with input-capable rights and waits for completion.
func (i *InputInjector) SyncDesktopNow() error {
	i.ensureWorker()
	done := make(chan error, 1)
	select {
	case <-i.closeCh:
		return nil
	case i.cmdCh <- inputCmd{syncOnly: true, done: done}:
	}
	select {
	case err := <-done:
		return err
	case <-i.closeCh:
		return nil
	case <-time.After(2 * time.Second):
		return nil
	}
}

// WakeDisplay nudges Windows to wake the display and stay awake while unlocking.
func (i *InputInjector) WakeDisplay() {
	if procSetThreadExecutionState.Find() == nil {
		_, _, _ = procSetThreadExecutionState.Call(esSystemRequired | esDisplayRequired)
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
	case i.cmdCh <- inputCmd{raw: in}:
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

func (i *InputInjector) now() time.Time {
	if i.nowFn != nil {
		return i.nowFn()
	}
	return time.Now()
}

func (i *InputInjector) getVirtualScreen() (vx, vy, vw, vh, sysMons int) {
	if i.virtualScreenFn != nil {
		return i.virtualScreenFn()
	}
	return VirtualScreenInfo()
}

func (i *InputInjector) displayGeometry() (ml, mt, mw, mh, mc, vx, vy, vw, vh, sysMons int) {
	i.mu.Lock()
	ml, mt, mw, mh, mc = i.monLeft, i.monTop, i.monWidth, i.monHeight, i.monCount
	vx, vy, vw, vh, sysMons = i.vx, i.vy, i.vw, i.vh, i.sysMons
	valid := i.virtValid
	updatedAt := i.virtUpdatedAt
	now := i.now()
	i.mu.Unlock()

	if !valid || now.Sub(updatedAt) >= virtualScreenCacheTTL {
		vx, vy, vw, vh, sysMons = i.getVirtualScreen()
		i.mu.Lock()
		i.vx, i.vy, i.vw, i.vh, i.sysMons = vx, vy, vw, vh, sysMons
		i.virtValid = true
		i.virtUpdatedAt = i.now()
		ml, mt, mw, mh, mc = i.monLeft, i.monTop, i.monWidth, i.monHeight, i.monCount
		i.mu.Unlock()
	}
	return
}

// SetMonitorRect sets the physical desktop bounds and attached monitor count for the captured monitor.
func (i *InputInjector) SetMonitorRect(left, top, width, height, count int) {
	vx, vy, vw, vh, sysMons := i.getVirtualScreen()
	now := i.now()
	i.mu.Lock()
	i.monLeft = left
	i.monTop = top
	i.monWidth = width
	i.monHeight = height
	i.monCount = count
	i.vx = vx
	i.vy = vy
	i.vw = vw
	i.vh = vh
	i.sysMons = sysMons
	i.virtValid = true
	i.virtUpdatedAt = now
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
	ml, mt, mw, mh, mc, vx, vy, vw, vh, sysMons := i.displayGeometry()
	effCount := resolveEffectiveMonCount(mc, sysMons)
	return mapScreenToMonitorNorm(screenX, screenY, ml, mt, mw, mh, vx, vy, vw, vh, effCount)
}

func (i *InputInjector) MoveAbs(xNorm, yNorm uint16) {
	ml, mt, mw, mh, mc, vx, vy, vw, vh, sysMons := i.displayGeometry()
	effCount := resolveEffectiveMonCount(mc, sysMons)
	dx, dy := mapNormToVirtualDesktop(xNorm, yNorm, ml, mt, mw, mh, vx, vy, vw, vh, effCount)

	i.ensureWorker()
	select {
	case <-i.closeCh:
		return
	default:
	}
	i.pendMu.Lock()
	i.pendHasAbs = true
	i.pendAbsX = dx
	i.pendAbsY = dy
	i.pendHasRel = false
	i.pendRelX = 0
	i.pendRelY = 0
	i.pendMu.Unlock()
	select {
	case i.moveNotifyCh <- struct{}{}:
	default:
	}
}

func (i *InputInjector) MoveRel(dx, dy int16) {
	if dx == 0 && dy == 0 {
		return
	}
	i.ensureWorker()
	select {
	case <-i.closeCh:
		return
	default:
	}
	i.pendMu.Lock()
	i.pendHasRel = true
	i.pendRelX += int32(dx)
	i.pendRelY += int32(dy)
	i.pendMu.Unlock()
	select {
	case i.moveNotifyCh <- struct{}{}:
	default:
	}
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

func isCapsLockOn() bool {
	if procGetKeyState.Find() != nil {
		return false
	}
	r, _, _ := procGetKeyState.Call(vkCapital)
	return (r & 1) != 0
}

func resolveASCIIKeystroke(r rune, vkScan int16, capsOn bool) (vk uint16, needShift bool, ok bool) {
	if r < 0x20 || r > 0x7E || vkScan == -1 {
		return 0, false, false
	}
	vk = uint16(vkScan & 0xFF)
	shiftState := uint16((vkScan >> 8) & 0xFF)
	// Skip Ctrl/Alt/AltGr chords and fall back to Unicode injection.
	if (shiftState & 0x06) != 0 {
		return 0, false, false
	}
	needShift = (shiftState & 0x01) != 0
	if ((r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z')) && capsOn {
		needShift = !needShift
	}
	return vk, needShift, true
}

func (i *InputInjector) resolveASCIIOnWorker(runes []rune) []resolvedRuneKey {
	i.ensureWorker()
	req := &resolveRunesReq{
		runes: runes,
		done:  make(chan []resolvedRuneKey, 1),
	}
	select {
	case <-i.closeCh:
		return nil
	case i.cmdCh <- inputCmd{resolve: req}:
	}
	select {
	case res := <-req.done:
		return res
	case <-i.closeCh:
		return nil
	case <-time.After(2 * time.Second):
		return nil
	}
}

func (i *InputInjector) typeRunesPaced(runes []rune, hold, gap time.Duration, shouldAbort func() bool) {
	if len(runes) == 0 {
		return
	}
	defer func() {
		for idx := range runes {
			runes[idx] = 0
		}
	}()

	_ = i.SyncDesktopNow()
	resolved := i.resolveASCIIOnWorker(runes)
	defer func() {
		for idx := range resolved {
			resolved[idx] = resolvedRuneKey{}
		}
	}()
	shiftScanRaw, _, _ := procMapVKeyW.Call(vkLShift, 0)
	shiftScan := uint16(shiftScanRaw)

	for idx, r := range runes {
		if shouldAbort != nil && shouldAbort() {
			return
		}
		usedVK := false
		if idx < len(resolved) && resolved[idx].ok {
			usedVK = true
			vk := resolved[idx].vk
			needShift := resolved[idx].needShift
			scanRaw, _, _ := procMapVKeyW.Call(uintptr(vk), 0)
			scan := uint16(scanRaw)
			if needShift {
				i.sendKeybd(keybdInput{wVk: vkLShift, wScan: shiftScan})
				time.Sleep(5 * time.Millisecond)
			}
			i.sendKeybd(keybdInput{wVk: vk, wScan: scan})
			if hold > 0 {
				time.Sleep(hold)
			}
			i.sendKeybd(keybdInput{wVk: vk, wScan: scan, dwFlags: keyEventKeyUp})
			if needShift {
				time.Sleep(5 * time.Millisecond)
				i.sendKeybd(keybdInput{wVk: vkLShift, wScan: shiftScan, dwFlags: keyEventKeyUp})
			}
		}
		if !usedVK {
			for _, u := range utf16.Encode([]rune{r}) {
				i.sendKeybd(keybdInput{wScan: u, dwFlags: keyEventUnicode})
				if hold > 0 {
					time.Sleep(hold)
				}
				i.sendKeybd(keybdInput{wScan: u, dwFlags: keyEventUnicode | keyEventKeyUp})
			}
		}
		if idx < len(runes)-1 && gap > 0 {
			time.Sleep(gap)
		}
	}
}

// TypeText injects arbitrary Unicode text (handy for mobile soft keyboards and unlock secrets).
func (i *InputInjector) TypeText(text string) {
	runes := []rune(text)
	if len(runes) > maxTypeTextRunes {
		runes = runes[:maxTypeTextRunes]
	}
	if IsSessionLocked() {
		i.typeRunesPaced(runes, 10*time.Millisecond, 15*time.Millisecond, nil)
		return
	}
	for _, u := range utf16.Encode(runes) {
		i.sendKeybd(keybdInput{wScan: u, dwFlags: keyEventUnicode})
		i.sendKeybd(keybdInput{wScan: u, dwFlags: keyEventUnicode | keyEventKeyUp})
	}
}

// TypeSecretBytes injects a password/PIN from a byte slice using paced real VK+ScanCode keystrokes
// (with Unicode fallback for non-ASCII) so Windows 10/11 LogonUI accepts it reliably, and zeroes memory.
func (i *InputInjector) TypeSecretBytes(secret []byte, shouldAbort func() bool) {
	if len(secret) == 0 {
		return
	}
	runes := make([]rune, 0, min(len(secret), maxTypeTextRunes))
	for off := 0; off < len(secret) && len(runes) < maxTypeTextRunes; {
		r, size := utf8.DecodeRune(secret[off:])
		if size <= 0 {
			break
		}
		runes = append(runes, r)
		off += size
	}
	i.typeRunesPaced(runes, 12*time.Millisecond, 22*time.Millisecond, shouldAbort)
}

// TypeTextBytes injects Unicode text from a byte slice so callers can immediately zero sensitive memory.
func (i *InputInjector) TypeTextBytes(secret []byte) {
	i.TypeSecretBytes(secret, nil)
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
