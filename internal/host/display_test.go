//go:build windows

package host

import (
	"testing"
	"unsafe"
)

func TestDisplayStructSizes(t *testing.T) {
	if got := unsafe.Sizeof(devModeW{}); got != 220 {
		t.Fatalf("devModeW size = %d, want 220", got)
	}
	if got := unsafe.Sizeof(displayDeviceW{}); got != 840 {
		t.Fatalf("displayDeviceW size = %d, want 840", got)
	}
}

func TestPickBestDisplayMode(t *testing.T) {
	modes := []DisplayMode{
		{Width: 2560, Height: 1600, Refresh: 165},
		{Width: 1920, Height: 1080, Refresh: 60},
		{Width: 1920, Height: 1080, Refresh: 120},
		{Width: 2400, Height: 1080, Refresh: 60},
		{Width: 1280, Height: 720, Refresh: 60},
	}

	exact, ok := PickBestDisplayMode(modes, 1920, 1080)
	if !ok || exact.Width != 1920 || exact.Height != 1080 || exact.Refresh != 120 {
		t.Fatalf("expected exact 1920x1080@120, got %+v ok=%v", exact, ok)
	}

	phone, ok := PickBestDisplayMode(modes, 2340, 1080)
	if !ok || phone.Width != 2400 || phone.Height != 1080 {
		t.Fatalf("expected closest ultrawide 2400x1080, got %+v ok=%v", phone, ok)
	}

	if _, ok := PickBestDisplayMode(nil, 1920, 1080); ok {
		t.Fatalf("expected false for empty mode list")
	}

	if _, ok := PickBestDisplayMode([]DisplayMode{{Width: 0, Height: 0}, {Width: -1, Height: 720}}, 1920, 1080); ok {
		t.Fatalf("expected false when all display modes are invalid")
	}
}
