//go:build windows

package host

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"unsafe"

	"plumedesk/proto"
)

// Native codec identifiers matching host/native/capture_api.h.
const (
	CodecH264 int32 = 0
	CodecH265 int32 = 1
)

// CaptureConfig matches C struct CaptureConfig in host/native/capture_api.h.
type CaptureConfig struct {
	Width        int32
	Height       int32
	FPS          int32
	BitrateKbps  int32
	OfficeMode   int32
	MonitorIndex int32
	Codec        int32
}

type nativeMonitorInfo struct {
	Index     int32
	Left      int32
	Top       int32
	Width     int32
	Height    int32
	IsPrimary int32
	Name      [64]byte
}

// CaptureInfo matches C struct CaptureInfo in host/native/capture_api.h.
type CaptureInfo struct {
	Width        int32
	Height       int32
	SrcWidth     int32
	SrcHeight    int32
	MonitorIndex int32
	MonitorLeft  int32
	MonitorTop   int32
	MonitorCount int32
	Codec        int32
	EncoderName  [64]byte
}

// Info holds Go-friendly capture metadata.
type Info struct {
	Width        int
	Height       int
	SrcWidth     int
	SrcHeight    int
	MonitorIndex int
	MonitorLeft  int
	MonitorTop   int
	MonitorCount int
	Codec        int32
	Encoder      string
}

// CodecName returns the protocol codec name ("h264" or "h265").
func (i Info) CodecName() string {
	if i.Codec == CodecH265 {
		return proto.CodecH265
	}
	return proto.CodecH264
}

// Capturer loads plume-capture.dll via pure Go syscall (CGO_ENABLED=0).
type Capturer struct {
	dllPath          string
	dll              *syscall.LazyDLL
	procCreate       *syscall.LazyProc
	procNextFrame    *syscall.LazyProc
	procRequestIDR   *syscall.LazyProc
	procUpdateConfig *syscall.LazyProc
	procSetBitrate   *syscall.LazyProc
	procGetInfo        *syscall.LazyProc
	procGetInfoSeq     *syscall.LazyProc
	procGetLastTimings *syscall.LazyProc
	procGetMonitors    *syscall.LazyProc
	procDestroy      *syscall.LazyProc

	mu  sync.RWMutex
	ctx uintptr
}

// DLLPath returns the resolved path of the loaded plume-capture.dll.
func (c *Capturer) DLLPath() string {
	return c.dllPath
}

// FindCaptureDLL locates plume-capture.dll strictly next to the executable unless explicitly provided.
func FindCaptureDLL(explicit string) (string, error) {
	if explicit != "" {
		if _, err := os.Stat(explicit); err == nil {
			return filepath.Abs(explicit)
		}
		return "", fmt.Errorf("capture dll not found at %s", explicit)
	}
	exe, err := os.Executable()
	if err != nil {
		return "", fmt.Errorf("locate executable: %w", err)
	}
	exe, err = filepath.Abs(exe)
	if err != nil {
		return "", fmt.Errorf("resolve executable path: %w", err)
	}
	candidate := filepath.Join(filepath.Dir(exe), "plume-capture.dll")
	if _, err := os.Stat(candidate); err == nil {
		return candidate, nil
	}
	return "", fmt.Errorf("plume-capture.dll not found next to executable (%s); pass -dll or place it beside plume-host.exe", candidate)
}

// NewCapturer loads the DLL and creates a capture + H.264 encoder context.
func NewCapturer(dllPath string, cfg CaptureConfig) (*Capturer, error) {
	dll := syscall.NewLazyDLL(dllPath)
	if err := dll.Load(); err != nil {
		return nil, fmt.Errorf("load %s: %w", dllPath, err)
	}

	c := &Capturer{
		dllPath:          dllPath,
		dll:              dll,
		procCreate:       dll.NewProc("CaptureCreate"),
		procNextFrame:    dll.NewProc("CaptureNextFrame"),
		procRequestIDR:   dll.NewProc("CaptureRequestIDR"),
		procUpdateConfig: dll.NewProc("CaptureUpdateConfig"),
		procSetBitrate:   dll.NewProc("CaptureSetBitrate"),
		procGetInfo:        dll.NewProc("CaptureGetInfo"),
		procGetInfoSeq:     dll.NewProc("CaptureGetInfoSeq"),
		procGetLastTimings: dll.NewProc("CaptureGetLastTimings"),
		procGetMonitors:    dll.NewProc("CaptureGetMonitors"),
		procDestroy:      dll.NewProc("CaptureDestroy"),
	}

	ctx, _, err := c.procCreate.Call(uintptr(unsafe.Pointer(&cfg)))
	if ctx == 0 {
		return nil, fmt.Errorf("CaptureCreate failed (err=%v)", err)
	}
	c.ctx = ctx
	return c, nil
}

// NextFrame fetches the next Annex-B H.264 frame into buf.
// Returns (0, false, nil) on timeout or unchanged frame in office mode.
func (c *Capturer) NextFrame(buf []byte, timeoutMs int) (int, bool, error) {
	if len(buf) == 0 {
		return 0, false, errors.New("empty capture buffer")
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.ctx == 0 {
		return 0, false, errors.New("capturer closed")
	}

	var key int32
	r, _, _ := c.procNextFrame.Call(
		c.ctx,
		uintptr(unsafe.Pointer(&buf[0])),
		uintptr(int32(len(buf))),
		uintptr(unsafe.Pointer(&key)),
		uintptr(int32(timeoutMs)),
	)
	n := int32(r)
	if n == -2 {
		return 0, false, errors.New("capture buffer too small")
	}
	if n < 0 {
		return 0, false, fmt.Errorf("CaptureNextFrame error code %d", n)
	}
	return int(n), key != 0, nil
}

// RequestIDR triggers an immediate IDR keyframe on the next encode.
func (c *Capturer) RequestIDR() {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.ctx != 0 {
		_, _, _ = c.procRequestIDR.Call(c.ctx)
	}
}

// UpdateConfig dynamically updates fps, bitrate, office_mode, monitor, and resolution.
func (c *Capturer) UpdateConfig(cfg CaptureConfig) error {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.ctx == 0 {
		return errors.New("capturer closed")
	}
	r, _, _ := c.procUpdateConfig.Call(c.ctx, uintptr(unsafe.Pointer(&cfg)))
	if int32(r) != 0 {
		return fmt.Errorf("CaptureUpdateConfig failed with code %d", int32(r))
	}
	return nil
}

// SetBitrate performs a lightweight lock-free bitrate update for ABR without resetting GOP or enumerating monitors.
func (c *Capturer) SetBitrate(kbps int32) error {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.ctx == 0 {
		return errors.New("capturer closed")
	}
	if err := c.procSetBitrate.Find(); err != nil {
		return err
	}
	r, _, _ := c.procSetBitrate.Call(c.ctx, uintptr(kbps))
	if int32(r) != 0 {
		return fmt.Errorf("CaptureSetBitrate failed with code %d", int32(r))
	}
	return nil
}

// Info queries capture resolution, monitor metadata, and encoder label.
func (c *Capturer) Info() Info {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.ctx == 0 {
		return Info{}
	}
	var ci CaptureInfo
	_, _, _ = c.procGetInfo.Call(c.ctx, uintptr(unsafe.Pointer(&ci)))
	encBytes := ci.EncoderName[:]
	if idx := bytes.IndexByte(encBytes, 0); idx >= 0 {
		encBytes = encBytes[:idx]
	}
	return Info{
		Width:        int(ci.Width),
		Height:       int(ci.Height),
		SrcWidth:     int(ci.SrcWidth),
		SrcHeight:    int(ci.SrcHeight),
		MonitorIndex: int(ci.MonitorIndex),
		MonitorLeft:  int(ci.MonitorLeft),
		MonitorTop:   int(ci.MonitorTop),
		MonitorCount: int(ci.MonitorCount),
		Codec:        ci.Codec,
		Encoder:      string(encBytes),
	}
}

// InfoSeq returns the monotonic metadata version from the native DLL, or (0, false) if unsupported.
func (c *Capturer) InfoSeq() (uint64, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.ctx == 0 {
		return 0, false
	}
	if err := c.procGetInfoSeq.Find(); err != nil {
		return 0, false
	}
	r, _, _ := c.procGetInfoSeq.Call(c.ctx)
	return uint64(r), true
}

// LastTimings returns the capture and encode durations (in microseconds) of the most recent frame.
func (c *Capturer) LastTimings() (captureUs, encodeUs int64, ok bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.ctx == 0 {
		return 0, 0, false
	}
	if err := c.procGetLastTimings.Find(); err != nil {
		return 0, 0, false
	}
	r, _, _ := c.procGetLastTimings.Call(
		c.ctx,
		uintptr(unsafe.Pointer(&captureUs)),
		uintptr(unsafe.Pointer(&encodeUs)),
	)
	return captureUs, encodeUs, int32(r) == 0
}

// ProbeCodec loads dllPath and returns true if the given native codec is supported.
func ProbeCodec(dllPath string, codec int32) bool {
	dll := syscall.NewLazyDLL(dllPath)
	if err := dll.Load(); err != nil {
		return false
	}
	proc := dll.NewProc("CaptureProbeCodec")
	if err := proc.Find(); err != nil {
		return false
	}
	r, _, _ := proc.Call(uintptr(codec))
	return int32(r) != 0
}

// Monitors returns the list of attached monitors detected by the native capturer.
func (c *Capturer) Monitors() []proto.MonitorInfo {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.ctx == 0 {
		return nil
	}
	const maxMon = 16
	var raw [maxMon]nativeMonitorInfo
	r, _, _ := c.procGetMonitors.Call(c.ctx, uintptr(unsafe.Pointer(&raw[0])), maxMon)
	n := int(int32(r))
	if n <= 0 {
		return nil
	}
	if n > maxMon {
		n = maxMon
	}
	out := make([]proto.MonitorInfo, 0, n)
	for i := 0; i < n; i++ {
		nameBytes := raw[i].Name[:]
		if idx := bytes.IndexByte(nameBytes, 0); idx >= 0 {
			nameBytes = nameBytes[:idx]
		}
		out = append(out, proto.MonitorInfo{
			Index:     int(raw[i].Index),
			Name:      string(nameBytes),
			Width:     int(raw[i].Width),
			Height:    int(raw[i].Height),
			IsPrimary: raw[i].IsPrimary != 0,
		})
	}
	return out
}

// Close releases all native capture and encoder resources.
func (c *Capturer) Close() {
	c.mu.Lock()
	defer c.mu.Unlock()
	ctx := c.ctx
	c.ctx = 0
	if ctx != 0 {
		_, _, _ = c.procDestroy.Call(ctx)
	}
}
