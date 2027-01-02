//go:build windows

package host

import (
	"bytes"
	"errors"
	"fmt"
	"sync"
	"syscall"
	"unsafe"
)

type nativeAudioInfo struct {
	SampleRate int32
	Channels   int32
	BitrateBps int32
	DeviceName [128]byte
}

// AudioInfo holds Go-friendly WASAPI + Opus metadata.
type AudioInfo struct {
	SampleRate int
	Channels   int
	BitrateBps int
	DeviceName string
}

// AudioCapturer loads Audio* exports from plume-capture.dll via pure Go syscall.
type AudioCapturer struct {
	dll            *syscall.LazyDLL
	procCreate     *syscall.LazyProc
	procNextPacket *syscall.LazyProc
	procGetInfo    *syscall.LazyProc
	procDestroy    *syscall.LazyProc

	mu  sync.RWMutex
	ctx uintptr
}

var (
	audioDLLCacheMu sync.Mutex
	audioDLLCache   = make(map[string]*syscall.LazyDLL)
)

func loadAudioDLL(dllPath string) (*syscall.LazyDLL, error) {
	audioDLLCacheMu.Lock()
	dll := audioDLLCache[dllPath]
	if dll == nil {
		dll = syscall.NewLazyDLL(dllPath)
		audioDLLCache[dllPath] = dll
	}
	audioDLLCacheMu.Unlock()
	if err := dll.Load(); err != nil {
		return nil, fmt.Errorf("load %s: %w", dllPath, err)
	}
	return dll, nil
}

func NewAudioCapturer(dllPath string, bitrateBps int) (*AudioCapturer, error) {
	dll, err := loadAudioDLL(dllPath)
	if err != nil {
		return nil, err
	}

	a := &AudioCapturer{
		dll:            dll,
		procCreate:     dll.NewProc("AudioCreate"),
		procNextPacket: dll.NewProc("AudioNextPacket"),
		procGetInfo:    dll.NewProc("AudioGetInfo"),
		procDestroy:    dll.NewProc("AudioDestroy"),
	}
	if err := a.procCreate.Find(); err != nil {
		return nil, fmt.Errorf("audio exports missing: %w", err)
	}

	ctx, _, err := a.procCreate.Call(uintptr(int32(bitrateBps)))
	if ctx == 0 {
		return nil, fmt.Errorf("AudioCreate failed (err=%v)", err)
	}
	a.ctx = ctx
	return a, nil
}

// NextPacket returns (bytesWritten, durationMs, err). (0, 0, nil) means timeout or sustained silence.
func (a *AudioCapturer) NextPacket(buf []byte, timeoutMs int) (int, int, error) {
	if len(buf) == 0 {
		return 0, 0, errors.New("empty audio buffer")
	}
	a.mu.RLock()
	defer a.mu.RUnlock()
	if a.ctx == 0 {
		return 0, 0, errors.New("audio capturer closed")
	}

	var dur int32
	r, _, _ := a.procNextPacket.Call(
		a.ctx,
		uintptr(unsafe.Pointer(&buf[0])),
		uintptr(int32(len(buf))),
		uintptr(unsafe.Pointer(&dur)),
		uintptr(int32(timeoutMs)),
	)
	n := int32(r)
	if n == -2 {
		return 0, 0, errors.New("audio buffer too small")
	}
	if n < 0 {
		return 0, 0, fmt.Errorf("AudioNextPacket error code %d", n)
	}
	return int(n), int(dur), nil
}

func (a *AudioCapturer) Info() AudioInfo {
	a.mu.RLock()
	defer a.mu.RUnlock()
	if a.ctx == 0 {
		return AudioInfo{}
	}
	var ai nativeAudioInfo
	_, _, _ = a.procGetInfo.Call(a.ctx, uintptr(unsafe.Pointer(&ai)))
	nameBytes := ai.DeviceName[:]
	if idx := bytes.IndexByte(nameBytes, 0); idx >= 0 {
		nameBytes = nameBytes[:idx]
	}
	return AudioInfo{
		SampleRate: int(ai.SampleRate),
		Channels:   int(ai.Channels),
		BitrateBps: int(ai.BitrateBps),
		DeviceName: string(nameBytes),
	}
}

func (a *AudioCapturer) Close() {
	a.mu.Lock()
	defer a.mu.Unlock()
	ctx := a.ctx
	a.ctx = 0
	if ctx != 0 {
		_, _, _ = a.procDestroy.Call(ctx)
	}
}
