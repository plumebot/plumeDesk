//go:build windows

package host

import (
	"errors"
	"fmt"
	"log"
	"math"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	wsPopup          = 0x80000000
	wsExTopmost      = 0x00000008
	wsExTransparent  = 0x00000020
	wsExToolWindow   = 0x00000080
	wsExLayered      = 0x00080000
	wsExNoActivate   = 0x08000000
	lwaAlpha         = 0x00000002
	wdaExcludeCap    = 0x00000011 // WDA_EXCLUDEFROMCAPTURE (Windows 10 2004+)
	swHide           = 0
	swShowNA         = 8
	wmQuit           = 0x0012
	wmPaint          = 0x000F
	wmTimer          = 0x0113
	wmCancelMode     = 0x001F
	wmDisplayChange  = 0x007E
	wmWindowPosChg   = 0x0046
	wmAppRebuild     = 0x8001
	wmAppEnforce     = 0x8002
	privacyTimerID   = 1
	privacyTimerMs   = 250
	blackBrush       = 4
	smCxCursor       = 13
	smCyCursor       = 14
	smCxVirtual      = 78
	smCyVirtual      = 79
	zbidUIAccess     = 2

	hwndTopmost            = ^uintptr(0) // (HWND)-1
	hwndBottom             = uintptr(1)  // (HWND)1
	swpNoSize              = 0x0001
	swpNoMove              = 0x0002
	swpNoZOrder            = 0x0004
	swpNoActivate          = 0x0010
	swpShowWindow          = 0x0040
	swpHideWindow          = 0x0080
	swpAsyncWindowPos      = 0x4000
	gwHwndPrev             = 3
	gwOwner                = 4
	wineventOutCtx         = 0x0000
	evSysForegnd           = 0x0003
	evSysMenuPopupStart    = 0x0006
	evObjectCreate         = 0x8000
	evObjectReorder        = 0x8004
	evObjectLocationChange = 0x800B
	evObjectUncloaked      = 0x8018
	objidWindow            = 0
	spiSetCursors          = 0x0057
	processQueryLimitedInfo = 0x1000

	enumCurrentSettings = 0xFFFFFFFF
	displayDevActive    = 0x00000001
	cdsUpdateRegistry   = 0x00000001
	dispChangeSuccess   = 0
	dmPelsWidth         = 0x00080000
	dmPelsHeight        = 0x00100000
	dmDisplayFrequency  = 0x00400000
)

var (
	modGDI32                       = windows.NewLazySystemDLL("gdi32.dll")
	procGetStockObject             = modGDI32.NewProc("GetStockObject")
	procSetStretchBltMode          = modGDI32.NewProc("SetStretchBltMode")
	procStretchDIBits              = modGDI32.NewProc("StretchDIBits")
	procBeginPaint                 = user32.NewProc("BeginPaint")
	procEndPaint                   = user32.NewProc("EndPaint")
	procInvalidateRect             = user32.NewProc("InvalidateRect")
	procFillRect                   = user32.NewProc("FillRect")
	procGetClientRect              = user32.NewProc("GetClientRect")
	procCreateWindowInBand         = user32.NewProc("CreateWindowInBand")
	procSetLayeredWindowAttributes = user32.NewProc("SetLayeredWindowAttributes")
	procSetWindowDisplayAffinity   = user32.NewProc("SetWindowDisplayAffinity")
	procShowWindow                 = user32.NewProc("ShowWindow")
	procShowWindowAsync            = user32.NewProc("ShowWindowAsync")
	procSetWindowPos               = user32.NewProc("SetWindowPos")
	procPostThreadMessageW         = user32.NewProc("PostThreadMessageW")
	procGetWindow                  = user32.NewProc("GetWindow")
	procIsWindowVisible            = user32.NewProc("IsWindowVisible")
	procGetClassNameW              = user32.NewProc("GetClassNameW")
	procGetWindowThreadProcessId   = user32.NewProc("GetWindowThreadProcessId")
	procFindWindowW                = user32.NewProc("FindWindowW")
	procEnumWindows                = user32.NewProc("EnumWindows")
	procEnumDisplayMonitors        = user32.NewProc("EnumDisplayMonitors")
	procGetMonitorInfoW            = user32.NewProc("GetMonitorInfoW")
	procSetTimer                   = user32.NewProc("SetTimer")
	procKillTimer                  = user32.NewProc("KillTimer")
	procSetWinEventHook            = user32.NewProc("SetWinEventHook")
	procUnhookWinEvent             = user32.NewProc("UnhookWinEvent")
	procEnumDisplayDevicesW        = user32.NewProc("EnumDisplayDevicesW")
	procEnumDisplaySettingsW       = user32.NewProc("EnumDisplaySettingsW")
	procChangeDisplaySettingsExW   = user32.NewProc("ChangeDisplaySettingsExW")
	procCreateCursor               = user32.NewProc("CreateCursor")
	procDestroyCursor              = user32.NewProc("DestroyCursor")
	procCopyIcon                   = user32.NewProc("CopyIcon")
	procSetSystemCursor            = user32.NewProc("SetSystemCursor")
	procSystemParametersInfoW      = user32.NewProc("SystemParametersInfoW")
	procOpenProcess                = kernel32.NewProc("OpenProcess")
	procQueryFullProcessImageNameW = kernel32.NewProc("QueryFullProcessImageNameW")

	privacyClassOnce   sync.Once
	privacyClassErr    error
	privacyEnumOnce    sync.Once
	privacyEnumCB      uintptr
	privacyEnumMu      sync.Mutex
	privacyEnumRects   []winRect
	privacyWinEnumOnce sync.Once
	privacyWinEnumCB   uintptr
	privacyWinEnumMu   sync.Mutex
	privacyWinEnumList []uintptr
	privacyHookOnce    sync.Once
	privacyHookCB      uintptr
	activePrivacy      atomic.Pointer[PrivacyScreen]

	privacyCacheMu     sync.Mutex
	cachedExplorerPID  uint32
	cachedExplorerAt   time.Time
	procNameCache      = make(map[uint32]procNameCacheEntry)

	standardOCRCursors = []uintptr{
		32512, 32513, 32514, 32515, 32516,
		32631, 32640, 32641, 32642, 32643,
		32644, 32645, 32646, 32648, 32649,
		32650, 32651, 32671, 32672,
	}
)

type winRect struct {
	Left   int32
	Top    int32
	Right  int32
	Bottom int32
}

type winMonitorInfo struct {
	CBSize    uint32
	RCMonitor winRect
	RCWork    winRect
	DWFlags   uint32
}

type windowPos struct {
	HWnd            uintptr
	HWndInsertAfter uintptr
	X               int32
	Y               int32
	CX              int32
	CY              int32
	Flags           uint32
	_pad            uint32
}

// devModeW matches Win32 DEVMODEW (220 bytes on Windows).
type devModeW struct {
	DeviceName         [32]uint16
	SpecVersion        uint16
	DriverVersion      uint16
	Size               uint16
	DriverExtra        uint16
	Fields             uint32
	PositionX          int32
	PositionY          int32
	DisplayOrientation uint32
	DisplayFixedOutput uint32
	Color              int16
	Duplex             int16
	YResolution        int16
	TTOption           int16
	Collate            int16
	FormName           [32]uint16
	LogPixels          uint16
	BitsPerPel         uint32
	PelsWidth          uint32
	PelsHeight         uint32
	DisplayFlags       uint32
	DisplayFrequency   uint32
	ICMMethod          uint32
	ICMIntent          uint32
	MediaType          uint32
	DitherType         uint32
	Reserved1          uint32
	Reserved2          uint32
	PanningWidth       uint32
	PanningHeight      uint32
}

// displayDeviceW matches Win32 DISPLAY_DEVICEW (840 bytes on Windows).
type displayDeviceW struct {
	CB           uint32
	DeviceName   [32]uint16
	DeviceString [128]uint16
	StateFlags   uint32
	DeviceID     [128]uint16
	DeviceKey    [128]uint16
}

// DisplayMode describes a supported resolution and refresh rate.
type DisplayMode struct {
	Width   int
	Height  int
	Refresh int
}

type winPaintStruct struct {
	HDC         uintptr
	FErase      int32
	RCPaint     winRect
	FRestore    int32
	FIncUpdate  int32
	RGBReserved [32]byte
}

type bitmapInfoHeader struct {
	BiSize          uint32
	BiWidth         int32
	BiHeight        int32
	BiPlanes        uint16
	BiBitCount      uint16
	BiCompression   uint32
	BiSizeImage     uint32
	BiXPelsPerMeter int32
	BiYPelsPerMeter int32
	BiClrUsed       uint32
	BiClrImportant  uint32
}

type bitmapInfo struct {
	BmiHeader bitmapInfoHeader
	BmiColors [1]uint32
}

const (
	dibRGBColors    = 0
	srcCopy         = 0x00CC0020
	halftoneStretch = 4
)

type procNameCacheEntry struct {
	name      string
	expiresAt time.Time
}

const privacyCacheTTL = 5 * time.Second

type privacyWindowEntry struct {
	hwnd uintptr
	rect winRect
}

// PrivacyScreen creates per-monitor click-through topmost windows excluded from screen capture
// and suppresses taskbar thumbnail previews / explorer popups above them.
// Supports pure black (default), brand badge, or a persisted custom image.
// Requires Windows 10 2004+ (WDA_EXCLUDEFROMCAPTURE).
type PrivacyScreen struct {
	mu             sync.Mutex
	enabled        bool
	starting       bool
	closed         bool
	closing        atomic.Bool
	enforcePending atomic.Bool
	tid            uint32
	ctrlHwnd       uintptr
	windows        []privacyWindowEntry
	done           chan struct{}

	imgMu   sync.RWMutex
	imgCfg  PrivacyConfig
	imgBGRA []byte
	imgW    int
	imgH    int
}

// ReloadImage reloads the privacy screen appearance config and image from disk and repaints overlays.
func (p *PrivacyScreen) ReloadImage() {
	if p == nil {
		return
	}
	cfg := LoadPrivacyConfig()
	var bgra []byte
	var w, h int
	switch cfg.Mode {
	case PrivacyModeImage:
		if b, iw, ih, err := loadPrivacyBitmap(cfg); err == nil && len(b) > 0 {
			bgra, w, h = b, iw, ih
		} else {
			if err != nil {
				log.Printf("[privacy] load custom image failed, fallback to black: %v", err)
			}
			cfg.Mode = PrivacyModeBlack
		}
	case PrivacyModeBrand:
		bgra, w, h = buildBrandOverlayBGRA()
	}
	p.imgMu.Lock()
	p.imgCfg = cfg
	p.imgBGRA = bgra
	p.imgW = w
	p.imgH = h
	p.imgMu.Unlock()

	p.mu.Lock()
	entries := append([]privacyWindowEntry(nil), p.windows...)
	p.mu.Unlock()
	for _, e := range entries {
		if e.hwnd != 0 {
			_, _, _ = procInvalidateRect.Call(e.hwnd, 0, 1)
		}
	}
}

func (p *PrivacyScreen) paintWindow(hwnd uintptr) {
	var ps winPaintStruct
	hdc, _, _ := procBeginPaint.Call(hwnd, uintptr(unsafe.Pointer(&ps)))
	if hdc == 0 {
		return
	}
	defer procEndPaint.Call(hwnd, uintptr(unsafe.Pointer(&ps)))

	var rc winRect
	_, _, _ = procGetClientRect.Call(hwnd, uintptr(unsafe.Pointer(&rc)))
	winW := int(rc.Right - rc.Left)
	winH := int(rc.Bottom - rc.Top)
	if winW <= 0 || winH <= 0 {
		return
	}
	brush, _, _ := procGetStockObject.Call(blackBrush)
	_, _, _ = procFillRect.Call(hdc, uintptr(unsafe.Pointer(&rc)), brush)

	p.imgMu.RLock()
	cfg := p.imgCfg
	buf := p.imgBGRA
	srcW := p.imgW
	srcH := p.imgH
	p.imgMu.RUnlock()

	if len(buf) == 0 || srcW <= 0 || srcH <= 0 || cfg.Mode == PrivacyModeBlack {
		return
	}
	fit := cfg.Fit
	if cfg.Mode == PrivacyModeBrand {
		fit = PrivacyFitCenter
	}
	dx, dy, dw, dh := computeDrawRect(winW, winH, srcW, srcH, fit)
	bmi := bitmapInfo{
		BmiHeader: bitmapInfoHeader{
			BiSize:        uint32(unsafe.Sizeof(bitmapInfoHeader{})),
			BiWidth:       int32(srcW),
			BiHeight:      -int32(srcH), // top-down DIB
			BiPlanes:      1,
			BiBitCount:    32,
			BiCompression: 0, // BI_RGB
		},
	}
	_, _, _ = procSetStretchBltMode.Call(hdc, halftoneStretch)
	_, _, _ = procStretchDIBits.Call(
		hdc,
		uintptr(dx), uintptr(dy), uintptr(dw), uintptr(dh),
		0, 0, uintptr(srcW), uintptr(srcH),
		uintptr(unsafe.Pointer(&buf[0])),
		uintptr(unsafe.Pointer(&bmi)),
		dibRGBColors,
		srcCopy,
	)
}

type privacyCursorHider struct {
	usingSysCur bool
	blank       uintptr
	saved       map[uintptr]uintptr
}

func cursorMaskDimensions(cw, ch int) (width, height, byteLen int) {
	if cw <= 0 {
		cw = 32
	}
	if ch <= 0 {
		ch = 32
	}
	if cw < 16 {
		cw = 16
	} else if cw > 128 {
		cw = 128
	}
	if ch < 16 {
		ch = 16
	} else if ch > 128 {
		ch = 128
	}
	// Align width up to a multiple of 8 for 1-bpp monochrome cursor masks.
	cw = (cw + 7) &^ 7
	stride := cw / 8
	return cw, ch, stride * ch
}

func (h *privacyCursorHider) Hide(hInst uintptr) {
	// Always use native-sized transparent cursor replacement via SetSystemCursor
	// because MagShowSystemCursor(FALSE) returns TRUE as a no-op without an active zoom transform.
	cw, ch, maskLen := cursorMaskDimensions(getSystemMetric(smCxCursor), getSystemMetric(smCyCursor))
	andMask := make([]byte, maskLen)
	for i := range andMask {
		andMask[i] = 0xFF
	}
	xorMask := make([]byte, maskLen)
	blank, _, _ := procCreateCursor.Call(
		hInst, 0, 0, uintptr(cw), uintptr(ch),
		uintptr(unsafe.Pointer(&andMask[0])),
		uintptr(unsafe.Pointer(&xorMask[0])),
	)
	if blank == 0 {
		log.Printf("[privacy] CreateCursor(%dx%d) failed", cw, ch)
		return
	}
	h.blank = blank
	h.saved = make(map[uintptr]uintptr, len(standardOCRCursors))
	replaced := 0
	for _, id := range standardOCRCursors {
		orig, _, _ := procLoadCursorW.Call(0, id)
		if orig != 0 {
			if dup, _, _ := procCopyIcon.Call(orig); dup != 0 {
				h.saved[id] = dup
			}
		}
		if dupBlank, _, _ := procCopyIcon.Call(blank); dupBlank != 0 {
			if ok, _, _ := procSetSystemCursor.Call(dupBlank, id); ok != 0 {
				replaced++
			} else {
				_, _, _ = procDestroyCursor.Call(dupBlank)
			}
		}
	}
	h.usingSysCur = replaced > 0
	log.Printf("[privacy] system cursor hidden: replaced=%d/%d size=%dx%d", replaced, len(standardOCRCursors), cw, ch)
}

func (h *privacyCursorHider) Reassert() {
	if h.blank == 0 || !h.usingSysCur {
		return
	}
	for _, id := range standardOCRCursors {
		if dupBlank, _, _ := procCopyIcon.Call(h.blank); dupBlank != 0 {
			if ok, _, _ := procSetSystemCursor.Call(dupBlank, id); ok == 0 {
				_, _, _ = procDestroyCursor.Call(dupBlank)
			}
		}
	}
}

func (h *privacyCursorHider) Restore() {
	if h.usingSysCur {
		allRestored := len(h.saved) > 0
		for id, saved := range h.saved {
			if dup, _, _ := procCopyIcon.Call(saved); dup != 0 {
				if ok, _, _ := procSetSystemCursor.Call(dup, id); ok == 0 {
					_, _, _ = procDestroyCursor.Call(dup)
					allRestored = false
				}
			} else {
				allRestored = false
			}
			_, _, _ = procDestroyCursor.Call(saved)
		}
		h.saved = nil
		if !allRestored {
			_, _, _ = procSystemParametersInfoW.Call(spiSetCursors, 0, 0, 0)
		}
		h.usingSysCur = false
	} else {
		for _, saved := range h.saved {
			_, _, _ = procDestroyCursor.Call(saved)
		}
		h.saved = nil
	}
	if h.blank != 0 {
		_, _, _ = procDestroyCursor.Call(h.blank)
		h.blank = 0
	}
}

// NewPrivacyScreen constructs a disabled privacy screen controller.
func NewPrivacyScreen() *PrivacyScreen {
	return &PrivacyScreen{}
}

// Enabled reports whether the privacy screen overlay is currently active.
func (p *PrivacyScreen) Enabled() bool {
	if p == nil {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.enabled
}

// SetEnabled enables or disables the privacy screen overlay.
func (p *PrivacyScreen) SetEnabled(enable bool) error {
	if p == nil {
		return nil
	}
	if !enable {
		p.Close()
		return nil
	}
	p.mu.Lock()
	if p.enabled || p.starting {
		p.mu.Unlock()
		p.ReloadImage()
		return nil
	}
	p.closed = false
	p.closing.Store(false)
	p.starting = true
	p.mu.Unlock()

	p.ReloadImage()

	errCh := make(chan error, 1)
	doneCh := make(chan struct{})
	go p.runWindow(errCh, doneCh)
	if err := <-errCh; err != nil {
		p.mu.Lock()
		p.starting = false
		p.mu.Unlock()
		return err
	}
	p.mu.Lock()
	p.starting = false
	if p.closed {
		hwnd := p.ctrlHwnd
		tid := p.tid
		p.ctrlHwnd = 0
		p.tid = 0
		p.enabled = false
		p.mu.Unlock()
		wakePrivacyLoop(hwnd, tid)
		<-doneCh
		return nil
	}
	p.done = doneCh
	p.enabled = true
	p.mu.Unlock()
	return nil
}

func wakePrivacyLoop(ctrlHwnd uintptr, tid uint32) {
	posted := false
	if ctrlHwnd != 0 {
		if ok, _, _ := procPostMessageW.Call(ctrlHwnd, wmClose, 0, 0); ok != 0 {
			posted = true
		}
	}
	if !posted && tid != 0 {
		_, _, _ = procPostThreadMessageW.Call(uintptr(tid), wmQuit, 0, 0)
	}
}

// Close destroys all privacy screen windows if active.
func (p *PrivacyScreen) Close() {
	if p == nil {
		return
	}
	p.closing.Store(true)
	p.mu.Lock()
	p.closed = true
	hwnd := p.ctrlHwnd
	tid := p.tid
	done := p.done
	p.ctrlHwnd = 0
	p.tid = 0
	p.done = nil
	p.enabled = false
	p.mu.Unlock()
	wakePrivacyLoop(hwnd, tid)
	if done != nil {
		<-done
	}
}

func isSuppressedPopupClass(className string) bool {
	switch className {
	case "TaskListThumbnailWnd",
		"TaskListOverlayWnd",
		"NotifyIconOverflowWindow",
		"TopLevelWindowForOverflowXamlIsland",
		"Xaml_WindowedPopupClass",
		"PopupHost",
		"tooltips_class32":
		return true
	default:
		return false
	}
}

func isAlwaysSuppressedPopupClass(className string) bool {
	switch className {
	case "TaskListThumbnailWnd",
		"TaskListOverlayWnd",
		"NotifyIconOverflowWindow",
		"TopLevelWindowForOverflowXamlIsland":
		return true
	default:
		return false
	}
}

func isTaskbarWindowClass(className string) bool {
	switch className {
	case "Shell_TrayWnd", "Shell_SecondaryTrayWnd":
		return true
	default:
		return false
	}
}

func isShellProcessName(baseLower string) bool {
	switch baseLower {
	case "explorer.exe", "shellhost.exe", "shellexperiencehost.exe":
		return true
	default:
		return false
	}
}

func getProcessBaseName(pid uint32) string {
	if pid == 0 {
		return ""
	}
	hProc, _, _ := procOpenProcess.Call(processQueryLimitedInfo, 0, uintptr(pid))
	if hProc == 0 {
		return ""
	}
	defer windows.CloseHandle(windows.Handle(hProc))
	var buf [512]uint16
	size := uint32(len(buf))
	ok, _, _ := procQueryFullProcessImageNameW.Call(hProc, 0, uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&size)))
	if ok == 0 || size == 0 {
		return ""
	}
	full := syscall.UTF16ToString(buf[:size])
	if idx := strings.LastIndexAny(full, `\/`); idx >= 0 {
		full = full[idx+1:]
	}
	return strings.ToLower(full)
}

func getCachedProcessBaseName(pid uint32) string {
	if pid == 0 {
		return ""
	}
	now := time.Now()
	privacyCacheMu.Lock()
	if entry, ok := procNameCache[pid]; ok && now.Before(entry.expiresAt) {
		privacyCacheMu.Unlock()
		return entry.name
	}
	privacyCacheMu.Unlock()

	name := getProcessBaseName(pid)
	privacyCacheMu.Lock()
	if len(procNameCache) > 256 {
		for k, v := range procNameCache {
			if !now.Before(v.expiresAt) {
				delete(procNameCache, k)
			}
		}
	}
	procNameCache[pid] = procNameCacheEntry{
		name:      name,
		expiresAt: now.Add(privacyCacheTTL),
	}
	privacyCacheMu.Unlock()
	return name
}

func shouldSuppressPopup(hwnd uintptr, cls string, explorerPID uint32) bool {
	if cls == "Windows.UI.Core.CoreWindow" {
		return explorerPID != 0 && getWindowPID(hwnd) == explorerPID
	}
	if !isSuppressedPopupClass(cls) {
		return false
	}
	if isAlwaysSuppressedPopupClass(cls) {
		return true
	}
	pid := getWindowPID(hwnd)
	if explorerPID != 0 && pid == explorerPID {
		return true
	}
	if owner, _, _ := procGetWindow.Call(hwnd, gwOwner); owner != 0 {
		if (explorerPID != 0 && getWindowPID(owner) == explorerPID) || isTaskbarWindowClass(getWindowClassName(owner)) {
			return true
		}
	}
	if cls == "Xaml_WindowedPopupClass" || cls == "PopupHost" {
		return isShellProcessName(getCachedProcessBaseName(pid))
	}
	return false
}

func suppressPopupWindow(hwnd uintptr) {
	_, _, _ = procPostMessageW.Call(hwnd, wmCancelMode, 0, 0)
	_, _, _ = procShowWindowAsync.Call(hwnd, swHide)
	_, _, _ = procSetWindowPos.Call(
		hwnd,
		hwndBottom,
		0, 0, 0, 0,
		swpNoMove|swpNoSize|swpNoActivate|swpHideWindow|swpAsyncWindowPos,
	)
}

func enumTopLevelWindows() []uintptr {
	privacyWinEnumOnce.Do(func() {
		privacyWinEnumCB = syscall.NewCallback(func(hwnd, lParam uintptr) uintptr {
			privacyWinEnumList = append(privacyWinEnumList, hwnd)
			return 1
		})
	})
	privacyWinEnumMu.Lock()
	privacyWinEnumList = privacyWinEnumList[:0]
	_, _, _ = procEnumWindows.Call(privacyWinEnumCB, 0)
	list := append([]uintptr(nil), privacyWinEnumList...)
	privacyWinEnumMu.Unlock()
	return list
}

func (p *PrivacyScreen) isOverlayWindow(hwnd uintptr) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, e := range p.windows {
		if e.hwnd == hwnd {
			return true
		}
	}
	return false
}

func (p *PrivacyScreen) isPrimaryOverlay(hwnd uintptr) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.windows) > 0 && p.windows[0].hwnd == hwnd
}

func (p *PrivacyScreen) isCtrlWindow(hwnd uintptr) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return hwnd != 0 && p.ctrlHwnd == hwnd
}

func (p *PrivacyScreen) postEnforce() {
	if p.closing.Load() {
		return
	}
	if !p.enforcePending.CompareAndSwap(false, true) {
		return
	}
	p.mu.Lock()
	ch := p.ctrlHwnd
	p.mu.Unlock()
	if ch == 0 {
		p.enforcePending.Store(false)
		return
	}
	if ok, _, _ := procPostMessageW.Call(ch, wmAppEnforce, 0, 0); ok == 0 {
		p.enforcePending.Store(false)
	}
}

func enumActiveMonitorRects() []winRect {
	privacyEnumOnce.Do(func() {
		privacyEnumCB = syscall.NewCallback(func(hMon, hdc, lprc, dwData uintptr) uintptr {
			var mi winMonitorInfo
			mi.CBSize = uint32(unsafe.Sizeof(mi))
			if ok, _, _ := procGetMonitorInfoW.Call(hMon, uintptr(unsafe.Pointer(&mi))); ok != 0 {
				if mi.RCMonitor.Right > mi.RCMonitor.Left && mi.RCMonitor.Bottom > mi.RCMonitor.Top {
					privacyEnumRects = append(privacyEnumRects, mi.RCMonitor)
				}
			}
			return 1
		})
	})
	privacyEnumMu.Lock()
	privacyEnumRects = privacyEnumRects[:0]
	_, _, _ = procEnumDisplayMonitors.Call(0, 0, privacyEnumCB, 0)
	rects := append([]winRect(nil), privacyEnumRects...)
	privacyEnumMu.Unlock()
	if len(rects) == 0 {
		x, _, _ := procGetSystemMetrics.Call(smXVirtualScreen)
		y, _, _ := procGetSystemMetrics.Call(smYVirtualScreen)
		w, _, _ := procGetSystemMetrics.Call(smCxVirtual)
		h, _, _ := procGetSystemMetrics.Call(smCyVirtual)
		if w > 0 && h > 0 {
			rects = append(rects, winRect{Left: int32(int(x)), Top: int32(int(y)), Right: int32(int(x) + int(w)), Bottom: int32(int(y) + int(h))})
		}
	}
	return rects
}

func getWindowClassName(hwnd uintptr) string {
	var buf [128]uint16
	n, _, _ := procGetClassNameW.Call(hwnd, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)-1))
	if n == 0 {
		return ""
	}
	return syscall.UTF16ToString(buf[:n])
}

func getWindowPID(hwnd uintptr) uint32 {
	var pid uint32
	_, _, _ = procGetWindowThreadProcessId.Call(hwnd, uintptr(unsafe.Pointer(&pid)))
	return pid
}

func getExplorerPID() uint32 {
	now := time.Now()
	privacyCacheMu.Lock()
	if !cachedExplorerAt.IsZero() && now.Before(cachedExplorerAt) {
		pid := cachedExplorerPID
		privacyCacheMu.Unlock()
		return pid
	}
	privacyCacheMu.Unlock()

	var pid uint32
	if cn, err := syscall.UTF16PtrFromString("Shell_TrayWnd"); err == nil {
		if hwnd, _, _ := procFindWindowW.Call(uintptr(unsafe.Pointer(cn)), 0); hwnd != 0 {
			pid = getWindowPID(hwnd)
		}
	}
	privacyCacheMu.Lock()
	cachedExplorerPID = pid
	cachedExplorerAt = now.Add(privacyCacheTTL)
	privacyCacheMu.Unlock()
	return pid
}

func createPrivacyCtrlWindow(hInst uintptr) (uintptr, error) {
	cn, err := syscall.UTF16PtrFromString("PlumeDeskPrivacyOverlay")
	if err != nil {
		return 0, err
	}
	hwnd, _, cerr := procCreateWindowExW.Call(
		0,
		uintptr(unsafe.Pointer(cn)),
		0,
		0,
		0, 0, 0, 0,
		hwndMessage,
		0,
		hInst,
		0,
	)
	if hwnd == 0 {
		return 0, fmt.Errorf("CreateWindowExW privacy ctrl: %w", cerr)
	}
	return hwnd, nil
}

func (p *PrivacyScreen) createOverlayWindows(hInst uintptr) ([]privacyWindowEntry, error) {
	cn, _ := syscall.UTF16PtrFromString("PlumeDeskPrivacyOverlay")
	title, _ := syscall.UTF16PtrFromString("PlumeDesk Privacy Screen")
	rects := enumActiveMonitorRects()
	created := make([]privacyWindowEntry, 0, len(rects))
	cleanup := func() {
		for _, e := range created {
			if e.hwnd != 0 {
				_, _, _ = procDestroyWindow.Call(e.hwnd)
			}
		}
	}

	exStyle := uintptr(wsExTopmost | wsExToolWindow | wsExTransparent | wsExLayered | wsExNoActivate)
	canInBand := procCreateWindowInBand.Find() == nil
	usedInBand := false

	for _, r := range rects {
		w := int(r.Right - r.Left)
		h := int(r.Bottom - r.Top)
		if w <= 0 || h <= 0 {
			continue
		}
		var hwnd uintptr
		var createErr error
		var affOK uintptr
		var affErr error

		if canInBand {
			hwnd, _, _ = procCreateWindowInBand.Call(
				exStyle,
				uintptr(unsafe.Pointer(cn)),
				uintptr(unsafe.Pointer(title)),
				wsPopup,
				uintptr(r.Left), uintptr(r.Top), uintptr(w), uintptr(h),
				0, 0, hInst, 0,
				zbidUIAccess,
			)
			if hwnd != 0 {
				_, _, _ = procSetLayeredWindowAttributes.Call(hwnd, 0, 255, lwaAlpha)
				affOK, _, affErr = procSetWindowDisplayAffinity.Call(hwnd, wdaExcludeCap)
				if affOK != 0 {
					usedInBand = true
				} else {
					_, _, _ = procDestroyWindow.Call(hwnd)
					hwnd = 0
				}
			}
		}

		if hwnd == 0 {
			hwnd, _, createErr = procCreateWindowExW.Call(
				exStyle,
				uintptr(unsafe.Pointer(cn)),
				uintptr(unsafe.Pointer(title)),
				wsPopup,
				uintptr(r.Left), uintptr(r.Top), uintptr(w), uintptr(h),
				0, 0, hInst, 0,
			)
			if hwnd == 0 {
				cleanup()
				return nil, fmt.Errorf("CreateWindowExW privacy overlay: %w", createErr)
			}
			_, _, _ = procSetLayeredWindowAttributes.Call(hwnd, 0, 255, lwaAlpha)
			// CRITICAL: Only show overlay if OS guarantees it is excluded from screen capture.
			affOK, _, affErr = procSetWindowDisplayAffinity.Call(hwnd, wdaExcludeCap)
			if affOK == 0 {
				_, _, _ = procDestroyWindow.Call(hwnd)
				cleanup()
				return nil, fmt.Errorf("系统不支持防截屏隐私层 (WDA_EXCLUDEFROMCAPTURE): %w", affErr)
			}
		}
		created = append(created, privacyWindowEntry{hwnd: hwnd, rect: r})
	}
	if len(created) == 0 {
		return nil, errors.New("未检测到活动显示器")
	}
	log.Printf("[privacy] created %d overlay window(s) (uiAccessBand=%v)", len(created), usedInBand)
	for _, e := range created {
		_, _, _ = procShowWindow.Call(e.hwnd, swShowNA)
		w := e.rect.Right - e.rect.Left
		h := e.rect.Bottom - e.rect.Top
		_, _, _ = procSetWindowPos.Call(
			e.hwnd,
			hwndTopmost,
			uintptr(e.rect.Left), uintptr(e.rect.Top), uintptr(w), uintptr(h),
			swpNoActivate|swpShowWindow,
		)
	}
	return created, nil
}

func (p *PrivacyScreen) destroyOverlays(entries []privacyWindowEntry) {
	for _, e := range entries {
		if e.hwnd != 0 {
			_, _, _ = procDestroyWindow.Call(e.hwnd)
		}
	}
}

func (p *PrivacyScreen) enforceZOrderAndSuppressPreviews() {
	p.enforcePending.Store(false)
	if p.closing.Load() {
		return
	}
	p.mu.Lock()
	entries := append([]privacyWindowEntry(nil), p.windows...)
	p.mu.Unlock()
	if len(entries) == 0 {
		return
	}

	overlaySet := make(map[uintptr]bool, len(entries))
	for _, e := range entries {
		overlaySet[e.hwnd] = true
	}

	explorerPID := getExplorerPID()
	topWindows := enumTopLevelWindows()
	seenOverlays := 0
	needsTopmost := false

	for _, hwnd := range topWindows {
		if overlaySet[hwnd] {
			seenOverlays++
			continue
		}
		if vis, _, _ := procIsWindowVisible.Call(hwnd); vis == 0 {
			continue
		}
		cls := getWindowClassName(hwnd)
		if shouldSuppressPopup(hwnd, cls, explorerPID) {
			suppressPopupWindow(hwnd)
		}
		if seenOverlays < len(entries) {
			needsTopmost = true
			if isTaskbarWindowClass(cls) {
				_, _, _ = procSetWindowPos.Call(
					hwnd,
					entries[0].hwnd,
					0, 0, 0, 0,
					swpNoMove|swpNoSize|swpNoActivate|swpAsyncWindowPos,
				)
			}
		}
	}

	if needsTopmost {
		for _, e := range entries {
			w := e.rect.Right - e.rect.Left
			h := e.rect.Bottom - e.rect.Top
			_, _, _ = procSetWindowPos.Call(
				e.hwnd,
				hwndTopmost,
				uintptr(e.rect.Left), uintptr(e.rect.Top), uintptr(w), uintptr(h),
				swpNoActivate|swpShowWindow,
			)
		}
	}
}

func (p *PrivacyScreen) runWindow(errCh chan<- error, doneCh chan<- struct{}) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	defer close(doneCh)

	const clsName = "PlumeDeskPrivacyOverlay"
	privacyClassOnce.Do(func() {
		cn, err := syscall.UTF16PtrFromString(clsName)
		if err != nil {
			privacyClassErr = err
			return
		}
		hInst, _, _ := procGetModuleHandleW.Call(0)
		brush, _, _ := procGetStockObject.Call(blackBrush)
		wc := wndClassExW{
			cbSize:        uint32(unsafe.Sizeof(wndClassExW{})),
			lpfnWndProc:   syscall.NewCallback(privacyWndProc),
			hInstance:     hInst,
			hbrBackground: brush,
			lpszClassName: cn,
		}
		atom, _, regErr := procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc)))
		if atom == 0 {
			privacyClassErr = fmt.Errorf("RegisterClassExW privacy overlay: %w", regErr)
		}
	})
	if privacyClassErr != nil {
		errCh <- privacyClassErr
		return
	}

	hInst, _, _ := procGetModuleHandleW.Call(0)
	tidRaw, _, _ := procGetCurrentThreadId.Call()
	tid := uint32(tidRaw)

	ctrlHwnd, err := createPrivacyCtrlWindow(hInst)
	if err != nil {
		errCh <- err
		return
	}

	overlays, err := p.createOverlayWindows(hInst)
	if err != nil {
		_, _, _ = procDestroyWindow.Call(ctrlHwnd)
		errCh <- err
		return
	}

	// Abort cleanly if Close() raced with window creation.
	p.mu.Lock()
	if p.closed || p.closing.Load() {
		p.mu.Unlock()
		p.destroyOverlays(overlays)
		_, _, _ = procDestroyWindow.Call(ctrlHwnd)
		errCh <- nil
		return
	}
	p.tid = tid
	p.ctrlHwnd = ctrlHwnd
	p.windows = overlays
	p.mu.Unlock()

	activePrivacy.Store(p)
	defer activePrivacy.CompareAndSwap(p, nil)

	var hider privacyCursorHider
	hider.Hide(hInst)
	defer hider.Restore()

	// Install WinEvent hooks for immediate reaction to taskbar previews/popups/focus changes.
	privacyHookOnce.Do(func() {
		privacyHookCB = syscall.NewCallback(func(hHook uintptr, event uint32, hwnd uintptr, idObject, idChild int32, idThread, time uint32) uintptr {
			if idObject != objidWindow || hwnd == 0 {
				return 0
			}
			ps := activePrivacy.Load()
			if ps == nil || ps.closing.Load() || ps.isOverlayWindow(hwnd) || ps.isCtrlWindow(hwnd) {
				return 0
			}
			cls := getWindowClassName(hwnd)
			if shouldSuppressPopup(hwnd, cls, getExplorerPID()) {
				suppressPopupWindow(hwnd)
				ps.postEnforce()
				return 0
			}
			ps.postEnforce()
			return 0
		})
	})
	var hooks []uintptr
	for _, ev := range [][2]uint32{
		{evSysForegnd, evSysMenuPopupStart},
		{evObjectCreate, evObjectReorder},
		{evObjectUncloaked, evObjectUncloaked},
	} {
		h, _, _ := procSetWinEventHook.Call(
			uintptr(ev[0]),
			uintptr(ev[1]),
			0,
			privacyHookCB,
			0, 0,
			wineventOutCtx,
		)
		if h != 0 {
			hooks = append(hooks, h)
		}
	}
	defer func() {
		for _, h := range hooks {
			_, _, _ = procUnhookWinEvent.Call(h)
		}
	}()

	_, _, _ = procSetTimer.Call(ctrlHwnd, privacyTimerID, privacyTimerMs, 0)
	defer procKillTimer.Call(ctrlHwnd, privacyTimerID)

	p.enforceZOrderAndSuppressPreviews()
	errCh <- nil

	var msg winMsg
	for {
		ret, _, _ := procGetMessageW.Call(uintptr(unsafe.Pointer(&msg)), 0, 0, 0)
		if int32(ret) <= 0 {
			break
		}
		if msg.message == wmAppRebuild {
			if p.closing.Load() {
				break
			}
			p.mu.Lock()
			if p.closed {
				p.mu.Unlock()
				break
			}
			old := p.windows
			p.windows = nil
			p.mu.Unlock()
			p.destroyOverlays(old)

			next, cerr := p.createOverlayWindows(hInst)
			if cerr != nil {
				log.Printf("[privacy] rebuild overlays failed (keeping ctrl window alive): %v", cerr)
				continue
			}
			p.mu.Lock()
			if p.closed || p.closing.Load() {
				p.mu.Unlock()
				p.destroyOverlays(next)
				break
			}
			p.windows = next
			p.mu.Unlock()
			hider.Reassert()
			p.enforceZOrderAndSuppressPreviews()
			continue
		}
		_, _, _ = procTranslateMessage.Call(uintptr(unsafe.Pointer(&msg)))
		_, _, _ = procDispatchMessageW.Call(uintptr(unsafe.Pointer(&msg)))
	}

	p.mu.Lock()
	remaining := p.windows
	p.windows = nil
	ch := p.ctrlHwnd
	p.ctrlHwnd = 0
	p.tid = 0
	p.mu.Unlock()
	p.destroyOverlays(remaining)
	if ch != 0 {
		_, _, _ = procDestroyWindow.Call(ch)
	}
}

func privacyWndProc(hwnd uintptr, msg uint32, wParam, lParam uintptr) uintptr {
	ps := activePrivacy.Load()
	switch msg {
	case wmPaint:
		if ps != nil && ps.isOverlayWindow(hwnd) {
			ps.paintWindow(hwnd)
			return 0
		}
		return 0
	case wmWindowPosChg:
		if ps != nil && !ps.closing.Load() && lParam != 0 && ps.isOverlayWindow(hwnd) {
			var wp windowPos
			_, _, _ = procRtlMoveMem.Call(uintptr(unsafe.Pointer(&wp)), lParam, unsafe.Sizeof(wp))
			wp.Flags &^= swpNoZOrder
			wp.Flags &^= swpHideWindow
			wp.HWndInsertAfter = hwndTopmost
			_, _, _ = procRtlMoveMem.Call(lParam, uintptr(unsafe.Pointer(&wp)), unsafe.Sizeof(wp))
		}
		return 0
	case wmTimer, wmAppEnforce:
		if ps != nil && !ps.closing.Load() {
			ps.enforceZOrderAndSuppressPreviews()
		}
		return 0
	case wmDisplayChange:
		if ps != nil && !ps.closing.Load() && ps.isPrimaryOverlay(hwnd) {
			ps.mu.Lock()
			ch := ps.ctrlHwnd
			ps.mu.Unlock()
			if ch != 0 {
				_, _, _ = procPostMessageW.Call(ch, wmAppRebuild, 0, 0)
			}
		}
		return 0
	case wmClose:
		if ps != nil && (ps.isCtrlWindow(hwnd) || ps.closing.Load()) {
			ps.closing.Store(true)
			ps.mu.Lock()
			all := append([]privacyWindowEntry(nil), ps.windows...)
			ps.windows = nil
			ch := ps.ctrlHwnd
			ps.ctrlHwnd = 0
			ps.mu.Unlock()
			for _, e := range all {
				if e.hwnd != 0 && e.hwnd != hwnd {
					_, _, _ = procDestroyWindow.Call(e.hwnd)
				}
			}
			if ch != 0 && ch != hwnd {
				_, _, _ = procDestroyWindow.Call(ch)
			}
			_, _, _ = procDestroyWindow.Call(hwnd)
		}
		return 0
	case wmDestroy:
		if ps == nil || ps.closing.Load() {
			_, _, _ = procPostQuitMessage.Call(0)
		}
		return 0
	}
	ret, _, _ := procDefWindowProcW.Call(hwnd, uintptr(msg), wParam, lParam)
	return ret
}

// DetectVirtualDisplay reports whether an active virtual display driver (e.g. VDD/IddSampleDriver) is present.
func DetectVirtualDisplay() bool {
	keywords := []string{"virtual", "idd", "parsec", "sudovda", "indirect display", "mtt"}
	var dd displayDeviceW
	dd.CB = uint32(unsafe.Sizeof(dd))
	for i := uint32(0); i < 32; i++ {
		ok, _, _ := procEnumDisplayDevicesW.Call(0, uintptr(i), uintptr(unsafe.Pointer(&dd)), 0)
		if ok == 0 {
			break
		}
		if dd.StateFlags&displayDevActive == 0 {
			continue
		}
		desc := strings.ToLower(syscall.UTF16ToString(dd.DeviceString[:]))
		for _, kw := range keywords {
			if strings.Contains(desc, kw) {
				return true
			}
		}
	}
	return false
}

// PickBestDisplayMode selects the exact match if available, otherwise the closest aspect ratio and pixel area.
func PickBestDisplayMode(modes []DisplayMode, reqW, reqH int) (DisplayMode, bool) {
	if len(modes) == 0 || reqW <= 0 || reqH <= 0 {
		return DisplayMode{}, false
	}
	targetRatio := float64(reqW) / float64(reqH)
	targetArea := float64(reqW * reqH)

	var best DisplayMode
	foundAny := false
	bestScore := math.MaxFloat64
	foundExact := false
	for _, m := range modes {
		if m.Width <= 0 || m.Height <= 0 {
			continue
		}
		foundAny = true
		if m.Width == reqW && m.Height == reqH {
			if !foundExact || m.Refresh > best.Refresh {
				best = m
				foundExact = true
			}
			continue
		}
		if foundExact {
			continue
		}
		ratio := float64(m.Width) / float64(m.Height)
		ratioDiff := math.Abs(ratio - targetRatio)
		areaDiff := math.Abs(float64(m.Width*m.Height)-targetArea) / targetArea
		score := ratioDiff*10.0 + areaDiff - float64(m.Refresh)*0.0001
		if score < bestScore {
			bestScore = score
			best = m
		}
	}
	if !foundAny {
		return DisplayMode{}, false
	}
	return best, true
}

// DisplayController remembers and restores original display resolutions when matching client aspect ratios.
type DisplayController struct {
	mu         sync.Mutex
	savedModes map[string]devModeW
}

// NewDisplayController creates a display resolution controller.
func NewDisplayController() *DisplayController {
	return &DisplayController{
		savedModes: make(map[string]devModeW),
	}
}

// FindDisplayDeviceByRect returns the active Windows display device name (e.g. \\.\DISPLAY2)
// whose current desktop origin matches (left, top), or "" if unmatched.
func FindDisplayDeviceByRect(left, top int) string {
	var dd displayDeviceW
	dd.CB = uint32(unsafe.Sizeof(dd))
	for i := uint32(0); i < 32; i++ {
		ok, _, _ := procEnumDisplayDevicesW.Call(0, uintptr(i), uintptr(unsafe.Pointer(&dd)), 0)
		if ok == 0 {
			break
		}
		if dd.StateFlags&displayDevActive == 0 {
			continue
		}
		name := syscall.UTF16ToString(dd.DeviceName[:])
		if name == "" {
			continue
		}
		devPtr, err := syscall.UTF16PtrFromString(name)
		if err != nil {
			continue
		}
		var dm devModeW
		dm.Size = uint16(unsafe.Sizeof(dm))
		sok, _, _ := procEnumDisplaySettingsW.Call(uintptr(unsafe.Pointer(devPtr)), enumCurrentSettings, uintptr(unsafe.Pointer(&dm)))
		if sok != 0 && int(dm.PositionX) == left && int(dm.PositionY) == top {
			return name
		}
	}
	return ""
}

// MatchResolution switches the target monitor (empty = primary) to the best supported mode matching reqW×reqH.
func (d *DisplayController) MatchResolution(monitorName string, reqW, reqH int) (DisplayMode, error) {
	if reqW <= 0 || reqH <= 0 {
		return DisplayMode{}, errors.New("invalid target resolution")
	}
	var devPtr *uint16
	if monitorName != "" {
		devPtr, _ = syscall.UTF16PtrFromString(monitorName)
	}

	d.mu.Lock()
	defer d.mu.Unlock()

	if d.savedModes == nil {
		d.savedModes = make(map[string]devModeW)
	}
	if _, exists := d.savedModes[monitorName]; !exists {
		var cur devModeW
		cur.Size = uint16(unsafe.Sizeof(cur))
		ok, _, _ := procEnumDisplaySettingsW.Call(uintptr(unsafe.Pointer(devPtr)), enumCurrentSettings, uintptr(unsafe.Pointer(&cur)))
		if ok != 0 {
			d.savedModes[monitorName] = cur
		}
	}

	var modes []DisplayMode
	var dm devModeW
	dm.Size = uint16(unsafe.Sizeof(dm))
	for i := uint32(0); i < 512; i++ {
		ok, _, _ := procEnumDisplaySettingsW.Call(uintptr(unsafe.Pointer(devPtr)), uintptr(i), uintptr(unsafe.Pointer(&dm)))
		if ok == 0 {
			break
		}
		if dm.PelsWidth >= 640 && dm.PelsHeight >= 480 && (dm.BitsPerPel == 0 || dm.BitsPerPel == 32) {
			modes = append(modes, DisplayMode{
				Width:   int(dm.PelsWidth),
				Height:  int(dm.PelsHeight),
				Refresh: int(dm.DisplayFrequency),
			})
		}
	}

	best, ok := PickBestDisplayMode(modes, reqW, reqH)
	if !ok {
		return DisplayMode{}, errors.New("no supported display modes found")
	}

	var next devModeW
	next.Size = uint16(unsafe.Sizeof(next))
	next.Fields = dmPelsWidth | dmPelsHeight
	next.PelsWidth = uint32(best.Width)
	next.PelsHeight = uint32(best.Height)
	if best.Refresh > 0 {
		next.Fields |= dmDisplayFrequency
		next.DisplayFrequency = uint32(best.Refresh)
	}
	r, _, _ := procChangeDisplaySettingsExW.Call(
		uintptr(unsafe.Pointer(devPtr)),
		uintptr(unsafe.Pointer(&next)),
		0,
		0,
		0,
	)
	if int32(r) != dispChangeSuccess {
		return DisplayMode{}, fmt.Errorf("ChangeDisplaySettingsExW failed with code %d", int32(r))
	}
	return best, nil
}

// Restore reverts all monitors back to the original resolutions saved before MatchResolution.
func (d *DisplayController) Restore() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.savedModes) == 0 {
		return nil
	}
	var errs []error
	for devName, saved := range d.savedModes {
		var devPtr *uint16
		if devName != "" {
			devPtr, _ = syscall.UTF16PtrFromString(devName)
		}
		mode := saved
		r, _, _ := procChangeDisplaySettingsExW.Call(
			uintptr(unsafe.Pointer(devPtr)),
			uintptr(unsafe.Pointer(&mode)),
			0,
			0,
			0,
		)
		if int32(r) != dispChangeSuccess {
			errs = append(errs, fmt.Errorf("restore %q ChangeDisplaySettingsExW failed with code %d", devName, int32(r)))
			continue
		}
		delete(d.savedModes, devName)
	}
	return errors.Join(errs...)
}
