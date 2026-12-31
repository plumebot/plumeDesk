//go:build windows

package host

import (
	"errors"
	"fmt"
	"math"
	"runtime"
	"strings"
	"sync"
	"syscall"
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
	blackBrush       = 4
	smCxVirtual      = 78
	smCyVirtual      = 79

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
	procSetLayeredWindowAttributes = user32.NewProc("SetLayeredWindowAttributes")
	procSetWindowDisplayAffinity   = user32.NewProc("SetWindowDisplayAffinity")
	procShowWindow                 = user32.NewProc("ShowWindow")
	procEnumDisplayDevicesW        = user32.NewProc("EnumDisplayDevicesW")
	procEnumDisplaySettingsW       = user32.NewProc("EnumDisplaySettingsW")
	procChangeDisplaySettingsExW   = user32.NewProc("ChangeDisplaySettingsExW")

	privacyClassOnce sync.Once
	privacyClassErr  error
)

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

// PrivacyScreen creates a click-through black topmost window excluded from screen capture.
// Requires Windows 10 2004+ (WDA_EXCLUDEFROMCAPTURE).
type PrivacyScreen struct {
	mu       sync.Mutex
	enabled  bool
	starting bool
	closed   bool
	hwnd     uintptr
	done     chan struct{}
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
		return nil
	}
	p.closed = false
	p.starting = true
	p.mu.Unlock()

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
		hwnd := p.hwnd
		p.hwnd = 0
		p.enabled = false
		p.mu.Unlock()
		if hwnd != 0 {
			_, _, _ = procPostMessageW.Call(hwnd, wmClose, 0, 0)
		}
		<-doneCh
		return nil
	}
	p.done = doneCh
	p.enabled = true
	p.mu.Unlock()
	return nil
}

// Close destroys the privacy screen window if active.
func (p *PrivacyScreen) Close() {
	if p == nil {
		return
	}
	p.mu.Lock()
	p.closed = true
	hwnd := p.hwnd
	done := p.done
	p.hwnd = 0
	p.done = nil
	p.enabled = false
	p.mu.Unlock()
	if hwnd != 0 {
		_, _, _ = procPostMessageW.Call(hwnd, wmClose, 0, 0)
	}
	if done != nil {
		<-done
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

	cn, _ := syscall.UTF16PtrFromString(clsName)
	title, _ := syscall.UTF16PtrFromString("PlumeDesk Privacy Screen")
	hInst, _, _ := procGetModuleHandleW.Call(0)
	x, _, _ := procGetSystemMetrics.Call(smXVirtualScreen)
	y, _, _ := procGetSystemMetrics.Call(smYVirtualScreen)
	w, _, _ := procGetSystemMetrics.Call(smCxVirtual)
	h, _, _ := procGetSystemMetrics.Call(smCyVirtual)

	hwnd, _, createErr := procCreateWindowExW.Call(
		wsExTopmost|wsExToolWindow|wsExTransparent|wsExLayered|wsExNoActivate,
		uintptr(unsafe.Pointer(cn)),
		uintptr(unsafe.Pointer(title)),
		wsPopup,
		x, y, w, h,
		0, 0, hInst, 0,
	)
	if hwnd == 0 {
		errCh <- fmt.Errorf("CreateWindowExW privacy overlay: %w", createErr)
		return
	}

	_, _, _ = procSetLayeredWindowAttributes.Call(hwnd, 0, 255, lwaAlpha)

	// CRITICAL: Only show overlay if OS guarantees it is excluded from screen capture.
	if ok, _, affErr := procSetWindowDisplayAffinity.Call(hwnd, wdaExcludeCap); ok == 0 {
		_, _, _ = procDestroyWindow.Call(hwnd)
		errCh <- fmt.Errorf("系统不支持防截屏隐私层 (WDA_EXCLUDEFROMCAPTURE): %w", affErr)
		return
	}

	// Abort cleanly if Close() raced with window creation.
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		_, _, _ = procDestroyWindow.Call(hwnd)
		errCh <- nil
		return
	}
	p.hwnd = hwnd
	p.mu.Unlock()

	_, _, _ = procShowWindow.Call(hwnd, swShowNA)
	errCh <- nil

	var msg winMsg
	for {
		ret, _, _ := procGetMessageW.Call(uintptr(unsafe.Pointer(&msg)), 0, 0, 0)
		if int32(ret) <= 0 {
			break
		}
		_, _, _ = procTranslateMessage.Call(uintptr(unsafe.Pointer(&msg)))
		_, _, _ = procDispatchMessageW.Call(uintptr(unsafe.Pointer(&msg)))
	}
}

func privacyWndProc(hwnd uintptr, msg uint32, wParam, lParam uintptr) uintptr {
	switch msg {
	case wmClose:
		_, _, _ = procDestroyWindow.Call(hwnd)
		return 0
	case wmDestroy:
		_, _, _ = procPostQuitMessage.Call(0)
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

// DisplayController remembers and restores original display resolution when matching client aspect ratios.
type DisplayController struct {
	mu          sync.Mutex
	savedDevice string
	savedMode   *devModeW
}

// NewDisplayController creates a display resolution controller.
func NewDisplayController() *DisplayController {
	return &DisplayController{}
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

	if d.savedMode == nil {
		var cur devModeW
		cur.Size = uint16(unsafe.Sizeof(cur))
		ok, _, _ := procEnumDisplaySettingsW.Call(uintptr(unsafe.Pointer(devPtr)), enumCurrentSettings, uintptr(unsafe.Pointer(&cur)))
		if ok != 0 {
			copied := cur
			d.savedMode = &copied
			d.savedDevice = monitorName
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

// Restore reverts the monitor back to the original resolution saved before MatchResolution.
func (d *DisplayController) Restore() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.savedMode == nil {
		return nil
	}
	var devPtr *uint16
	if d.savedDevice != "" {
		devPtr, _ = syscall.UTF16PtrFromString(d.savedDevice)
	}
	r, _, _ := procChangeDisplaySettingsExW.Call(
		uintptr(unsafe.Pointer(devPtr)),
		uintptr(unsafe.Pointer(d.savedMode)),
		0,
		0,
		0,
	)
	if int32(r) != dispChangeSuccess {
		return fmt.Errorf("restore ChangeDisplaySettingsExW failed with code %d", int32(r))
	}
	d.savedMode = nil
	d.savedDevice = ""
	return nil
}
