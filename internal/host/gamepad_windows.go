//go:build windows

package host

import (
	"errors"
	"fmt"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
	"plumedesk/proto"
)

const (
	vigemFileDeviceBusEnum = 0x002A
	vigemMethodBuffered    = 0
	vigemFileWriteData     = 2
	vigemIOCTLBase         = 0x801

	vigemCommonVersion      = 0x0001
	vigemTargetXbox360Wired = 0

	vigemDefaultVendorID  uint16 = 0x045E
	vigemDefaultProductID uint16 = 0x028E

	digcfPresent         = 0x00000002
	digcfDeviceInterface = 0x00000010

	errNoMoreItems       syscall.Errno = 259
	errInsufficientBuf   syscall.Errno = 122
	errInvalidFunction   syscall.Errno = 1
	maxGamepadSlots                    = 4
	maxViGEmProbeSerials               = 16
)

func ctlCode(deviceType, function, method, access uint32) uint32 {
	return (deviceType << 16) | (access << 14) | (function << 2) | method
}

var (
	ioctlVigemPluginTarget    = ctlCode(vigemFileDeviceBusEnum, vigemIOCTLBase+0x000, vigemMethodBuffered, vigemFileWriteData) // 0x002AA004
	ioctlVigemUnplugTarget    = ctlCode(vigemFileDeviceBusEnum, vigemIOCTLBase+0x001, vigemMethodBuffered, vigemFileWriteData) // 0x002AA008
	ioctlVigemCheckVersion    = ctlCode(vigemFileDeviceBusEnum, vigemIOCTLBase+0x002, vigemMethodBuffered, vigemFileWriteData) // 0x002AA00C
	ioctlVigemWaitDeviceReady = ctlCode(vigemFileDeviceBusEnum, vigemIOCTLBase+0x003, vigemMethodBuffered, vigemFileWriteData) // 0x002AA010
	ioctlXusbSubmitReport     = ctlCode(vigemFileDeviceBusEnum, vigemIOCTLBase+0x202, vigemMethodBuffered, vigemFileWriteData) // 0x002AA80C

	// GUID_DEVINTERFACE_BUSENUM_VIGEM: {96E42B22-F5E9-42F8-B043-ED0F932F014F}
	guidViGEmBus = winGUID{
		Data1: 0x96E42B22,
		Data2: 0xF5E9,
		Data3: 0x42F8,
		Data4: [8]byte{0xB0, 0x43, 0xED, 0x0F, 0x93, 0x2F, 0x01, 0x4F},
	}

	modSetupAPI                        = windows.NewLazySystemDLL("setupapi.dll")
	procSetupDiGetClassDevsW           = modSetupAPI.NewProc("SetupDiGetClassDevsW")
	procSetupDiEnumDeviceInterfaces    = modSetupAPI.NewProc("SetupDiEnumDeviceInterfaces")
	procSetupDiGetDeviceInterfaceDetlW = modSetupAPI.NewProc("SetupDiGetDeviceInterfaceDetailW")
	procSetupDiDestroyDeviceInfoList   = modSetupAPI.NewProc("SetupDiDestroyDeviceInfoList")
)

type winGUID struct {
	Data1 uint32
	Data2 uint16
	Data3 uint16
	Data4 [8]byte
}

type spDeviceInterfaceData struct {
	cbSize             uint32
	interfaceClassGUID winGUID
	flags              uint32
	reserved           uintptr
}

type vigemCheckVersion struct {
	Size    uint32
	Version uint32
}

type vigemPluginTarget struct {
	Size       uint32
	SerialNo   uint32
	TargetType uint32
	VendorID   uint16
	ProductID  uint16
}

type vigemUnplugTarget struct {
	Size     uint32
	SerialNo uint32
}

type vigemWaitDeviceReady struct {
	Size     uint32
	SerialNo uint32
}

type xusbReport struct {
	Buttons      uint16
	LeftTrigger  uint8
	RightTrigger uint8
	ThumbLX      int16
	ThumbLY      int16
	ThumbRX      int16
	ThumbRY      int16
}

type xusbSubmitReport struct {
	Size     uint32
	SerialNo uint32
	Report   xusbReport
}

// ErrViGEmUnavailable indicates the ViGEmBus kernel driver is not installed or accessible.
var ErrViGEmUnavailable = errors.New("ViGEmBus driver not detected")

// GamepadInjector emulates up to 4 wired Xbox 360 controllers via ViGEmBus IOCTLs (CGO_ENABLED=0).
type GamepadInjector struct {
	mu         sync.Mutex
	available  bool
	closed     bool
	devicePath string
	handle     syscall.Handle
	slots      map[uint8]uint32 // gamepad index (0..3) -> ViGEmBus SerialNo

	pendMu     sync.Mutex
	pending    [maxGamepadSlots]proto.GamepadState
	hasPending [maxGamepadSlots]bool
	pendNotify chan struct{}
	workerOnce sync.Once
	workerStop chan struct{}
	workerDone chan struct{}
}

// NewGamepadInjector probes for ViGEmBus presence without plugging in any virtual device.
func NewGamepadInjector() *GamepadInjector {
	path, err := findViGEmDevicePath()
	return &GamepadInjector{
		available:  err == nil && path != "",
		devicePath: path,
		handle:     syscall.InvalidHandle,
		slots:      make(map[uint8]uint32),
		pendNotify: make(chan struct{}, 1),
		workerStop: make(chan struct{}),
		workerDone: make(chan struct{}),
	}
}

func (g *GamepadInjector) ensureWorker() {
	g.workerOnce.Do(func() {
		go g.workerLoop()
	})
}

func (g *GamepadInjector) workerLoop() {
	defer close(g.workerDone)
	for {
		select {
		case <-g.workerStop:
			return
		case <-g.pendNotify:
		}
		for {
			var batch []proto.GamepadState
			g.pendMu.Lock()
			for idx := 0; idx < maxGamepadSlots; idx++ {
				if g.hasPending[idx] {
					batch = append(batch, g.pending[idx])
					g.hasPending[idx] = false
				}
			}
			g.pendMu.Unlock()
			if len(batch) == 0 {
				break
			}
			for _, st := range batch {
				select {
				case <-g.workerStop:
					return
				default:
				}
				_ = g.applyUpdate(st)
			}
		}
	}
}

func (g *GamepadInjector) applyUpdate(state proto.GamepadState) error {
	g.mu.Lock()
	defer g.mu.Unlock()

	if g.closed {
		return nil
	}
	if !g.available {
		return ErrViGEmUnavailable
	}
	if err := g.ensureHandleLocked(); err != nil {
		return err
	}
	serial, ok := g.slots[state.Index]
	if !ok {
		var err error
		serial, err = g.pluginLocked(state.Index)
		if err != nil {
			return err
		}
		g.slots[state.Index] = serial
	}
	return g.submitReportLocked(serial, xusbReport{
		Buttons:      state.Buttons,
		LeftTrigger:  state.LeftTrigger,
		RightTrigger: state.RightTrigger,
		ThumbLX:      state.ThumbLX,
		ThumbLY:      state.ThumbLY,
		ThumbRX:      state.ThumbRX,
		ThumbRY:      state.ThumbRY,
	})
}

// Available reports whether ViGEmBus was detected on the host.
func (g *GamepadInjector) Available() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.available
}

// Active reports whether at least one virtual Xbox 360 controller is currently plugged in.
func (g *GamepadInjector) Active() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return len(g.slots) > 0
}

// Update lazily plugs in a virtual Xbox 360 controller for state.Index and submits its report.
// Uses a single-slot latest-state background worker so first plug-in never blocks the input DataChannel.
func (g *GamepadInjector) Update(state proto.GamepadState) error {
	if state.Index >= maxGamepadSlots {
		return fmt.Errorf("gamepad index %d out of range", state.Index)
	}

	g.mu.Lock()
	closed := g.closed
	avail := g.available
	g.mu.Unlock()
	if closed {
		return nil
	}
	if !avail {
		return ErrViGEmUnavailable
	}

	g.ensureWorker()
	g.pendMu.Lock()
	g.pending[state.Index] = state
	g.hasPending[state.Index] = true
	g.pendMu.Unlock()
	select {
	case g.pendNotify <- struct{}{}:
	default:
	}
	return nil
}

// Disconnect zeros and unplugs a single virtual controller slot.
func (g *GamepadInjector) Disconnect(index uint8) {
	if index < maxGamepadSlots {
		g.pendMu.Lock()
		g.hasPending[index] = false
		g.pendMu.Unlock()
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.unplugSlotLocked(index)
	if len(g.slots) == 0 {
		g.closeHandleLocked()
	}
}

// Close zeros and unplugs all virtual controllers and closes the ViGEmBus handle.
func (g *GamepadInjector) Close() {
	g.mu.Lock()
	already := g.closed
	g.closed = true
	g.mu.Unlock()
	if !already {
		close(g.workerStop)
		g.workerOnce.Do(func() {
			close(g.workerDone)
		})
		<-g.workerDone
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	for idx := range g.slots {
		g.unplugSlotLocked(idx)
	}
	g.closeHandleLocked()
}

func (g *GamepadInjector) ensureHandleLocked() error {
	if g.handle != 0 && g.handle != syscall.InvalidHandle {
		return nil
	}
	pathPtr, err := syscall.UTF16PtrFromString(g.devicePath)
	if err != nil {
		return err
	}
	h, err := syscall.CreateFile(
		pathPtr,
		syscall.GENERIC_READ|syscall.GENERIC_WRITE,
		syscall.FILE_SHARE_READ|syscall.FILE_SHARE_WRITE,
		nil,
		syscall.OPEN_EXISTING,
		syscall.FILE_ATTRIBUTE_NORMAL,
		0,
	)
	if err != nil {
		return fmt.Errorf("open ViGEmBus %s: %w", g.devicePath, err)
	}

	ver := vigemCheckVersion{
		Size:    uint32(unsafe.Sizeof(vigemCheckVersion{})),
		Version: vigemCommonVersion,
	}
	var bytesReturned uint32
	err = syscall.DeviceIoControl(
		h,
		ioctlVigemCheckVersion,
		(*byte)(unsafe.Pointer(&ver)),
		uint32(unsafe.Sizeof(ver)),
		nil,
		0,
		&bytesReturned,
		nil,
	)
	if err != nil {
		_ = syscall.CloseHandle(h)
		return fmt.Errorf("ViGEmBus version check failed: %w", err)
	}
	g.handle = h
	return nil
}

func (g *GamepadInjector) pluginLocked(index uint8) (uint32, error) {
	used := make(map[uint32]bool, len(g.slots))
	for _, s := range g.slots {
		used[s] = true
	}

	var lastErr error
	for s := uint32(index) + 1; s <= maxViGEmProbeSerials; s++ {
		if used[s] {
			continue
		}
		req := vigemPluginTarget{
			Size:       uint32(unsafe.Sizeof(vigemPluginTarget{})),
			SerialNo:   s,
			TargetType: vigemTargetXbox360Wired,
			VendorID:   vigemDefaultVendorID,
			ProductID:  vigemDefaultProductID,
		}
		var bytesReturned uint32
		err := syscall.DeviceIoControl(
			g.handle,
			ioctlVigemPluginTarget,
			(*byte)(unsafe.Pointer(&req)),
			uint32(unsafe.Sizeof(req)),
			nil,
			0,
			&bytesReturned,
			nil,
		)
		if err != nil {
			lastErr = err
			continue
		}

		// ViGEmBus v1.17+ supports WAIT_DEVICE_READY; older versions return ERROR_INVALID_FUNCTION.
		waitReq := vigemWaitDeviceReady{
			Size:     uint32(unsafe.Sizeof(vigemWaitDeviceReady{})),
			SerialNo: s,
		}
		if werr := syscall.DeviceIoControl(
			g.handle,
			ioctlVigemWaitDeviceReady,
			(*byte)(unsafe.Pointer(&waitReq)),
			uint32(unsafe.Sizeof(waitReq)),
			nil,
			0,
			&bytesReturned,
			nil,
		); werr != nil && !errors.Is(werr, errInvalidFunction) {
			// Best effort: continue even if WAIT_DEVICE_READY is unsupported.
		}
		return s, nil
	}
	if lastErr == nil {
		lastErr = errors.New("no free ViGEmBus serial slot")
	}
	return 0, fmt.Errorf("ViGEmBus plugin target failed: %w", lastErr)
}

func (g *GamepadInjector) submitReportLocked(serial uint32, rep xusbReport) error {
	req := xusbSubmitReport{
		Size:     uint32(unsafe.Sizeof(xusbSubmitReport{})),
		SerialNo: serial,
		Report:   rep,
	}
	var bytesReturned uint32
	return syscall.DeviceIoControl(
		g.handle,
		ioctlXusbSubmitReport,
		(*byte)(unsafe.Pointer(&req)),
		uint32(unsafe.Sizeof(req)),
		nil,
		0,
		&bytesReturned,
		nil,
	)
}

func (g *GamepadInjector) unplugSlotLocked(index uint8) {
	serial, ok := g.slots[index]
	if !ok {
		return
	}
	delete(g.slots, index)
	if g.handle == 0 || g.handle == syscall.InvalidHandle {
		return
	}
	// Zero all buttons/sticks/triggers before unplugging so games see neutral state.
	_ = g.submitReportLocked(serial, xusbReport{})
	req := vigemUnplugTarget{
		Size:     uint32(unsafe.Sizeof(vigemUnplugTarget{})),
		SerialNo: serial,
	}
	var bytesReturned uint32
	_ = syscall.DeviceIoControl(
		g.handle,
		ioctlVigemUnplugTarget,
		(*byte)(unsafe.Pointer(&req)),
		uint32(unsafe.Sizeof(req)),
		nil,
		0,
		&bytesReturned,
		nil,
	)
}

func (g *GamepadInjector) closeHandleLocked() {
	if g.handle != 0 && g.handle != syscall.InvalidHandle {
		_ = syscall.CloseHandle(g.handle)
	}
	g.handle = syscall.InvalidHandle
}

func findViGEmDevicePath() (string, error) {
	devInfo, _, err := procSetupDiGetClassDevsW.Call(
		uintptr(unsafe.Pointer(&guidViGEmBus)),
		0,
		0,
		uintptr(digcfPresent|digcfDeviceInterface),
	)
	if devInfo == uintptr(syscall.InvalidHandle) {
		return "", fmt.Errorf("SetupDiGetClassDevsW: %w", err)
	}
	defer procSetupDiDestroyDeviceInfoList.Call(devInfo)

	var ifData spDeviceInterfaceData
	ifData.cbSize = uint32(unsafe.Sizeof(ifData))
	ok, _, err := procSetupDiEnumDeviceInterfaces.Call(
		devInfo,
		0,
		uintptr(unsafe.Pointer(&guidViGEmBus)),
		0,
		uintptr(unsafe.Pointer(&ifData)),
	)
	if ok == 0 {
		if errors.Is(err, errNoMoreItems) {
			return "", ErrViGEmUnavailable
		}
		return "", ErrViGEmUnavailable
	}

	var required uint32
	_, _, err = procSetupDiGetDeviceInterfaceDetlW.Call(
		devInfo,
		uintptr(unsafe.Pointer(&ifData)),
		0,
		0,
		uintptr(unsafe.Pointer(&required)),
		0,
	)
	if required == 0 && !errors.Is(err, errInsufficientBuf) {
		return "", ErrViGEmUnavailable
	}
	if required < 8 {
		return "", ErrViGEmUnavailable
	}

	buf := make([]byte, required)
	// SP_DEVICE_INTERFACE_DETAIL_DATA_W.cbSize is 8 on 64-bit Windows, 6 on 32-bit.
	cbSize := uint32(6)
	if unsafe.Sizeof(uintptr(0)) == 8 {
		cbSize = 8
	}
	*(*uint32)(unsafe.Pointer(&buf[0])) = cbSize

	ok, _, err = procSetupDiGetDeviceInterfaceDetlW.Call(
		devInfo,
		uintptr(unsafe.Pointer(&ifData)),
		uintptr(unsafe.Pointer(&buf[0])),
		uintptr(required),
		uintptr(unsafe.Pointer(&required)),
		0,
	)
	if ok == 0 {
		return "", fmt.Errorf("SetupDiGetDeviceInterfaceDetailW: %w", err)
	}

	// DevicePath (UTF-16 NUL-terminated) always begins at byte offset 4.
	u16Len := (len(buf) - 4) / 2
	if u16Len <= 0 {
		return "", ErrViGEmUnavailable
	}
	u16 := unsafe.Slice((*uint16)(unsafe.Pointer(&buf[4])), u16Len)
	return syscall.UTF16ToString(u16), nil
}
