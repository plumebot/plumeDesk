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
	if got := unsafe.Sizeof(windowPos{}); got != 40 {
		t.Fatalf("windowPos size = %d, want 40", got)
	}
	if got := unsafe.Sizeof(winMonitorInfo{}); got != 40 {
		t.Fatalf("winMonitorInfo size = %d, want 40", got)
	}
}

func TestSuppressedPopupClasses(t *testing.T) {
	allSuppressed := []string{
		"TaskListThumbnailWnd",
		"TaskListOverlayWnd",
		"NotifyIconOverflowWindow",
		"TopLevelWindowForOverflowXamlIsland",
		"Xaml_WindowedPopupClass",
		"PopupHost",
		"tooltips_class32",
	}
	for _, cls := range allSuppressed {
		if !isSuppressedPopupClass(cls) {
			t.Fatalf("expected %q to be suppressed in privacy mode", cls)
		}
	}
	for _, cls := range []string{"Chrome_WidgetWin_1", "Notepad", "CabinetWClass"} {
		if isSuppressedPopupClass(cls) {
			t.Fatalf("did not expect normal window class %q to be suppressed", cls)
		}
	}
	for _, cls := range []string{
		"TaskListThumbnailWnd",
		"TaskListOverlayWnd",
		"NotifyIconOverflowWindow",
		"TopLevelWindowForOverflowXamlIsland",
	} {
		if !isAlwaysSuppressedPopupClass(cls) {
			t.Fatalf("expected %q to be always suppressed", cls)
		}
	}
	if isAlwaysSuppressedPopupClass("Xaml_WindowedPopupClass") || isAlwaysSuppressedPopupClass("tooltips_class32") {
		t.Fatalf("did not expect generic popup/tooltip class to be unconditionally suppressed")
	}
	if !isTaskbarWindowClass("Shell_TrayWnd") || !isTaskbarWindowClass("Shell_SecondaryTrayWnd") {
		t.Fatalf("expected taskbar classes to be recognized")
	}
	if isTaskbarWindowClass("Notepad") {
		t.Fatalf("did not expect Notepad to be recognized as taskbar class")
	}
	for _, name := range []string{"explorer.exe", "shellhost.exe", "shellexperiencehost.exe"} {
		if !isShellProcessName(name) {
			t.Fatalf("expected %q to be recognized as shell process", name)
		}
	}
	if isShellProcessName("chrome.exe") || isShellProcessName("notepad.exe") {
		t.Fatalf("did not expect normal app to be recognized as shell process")
	}
}

func TestStandardOCRCursorsAndMaskSizing(t *testing.T) {
	if len(standardOCRCursors) != 19 {
		t.Fatalf("expected 19 standard OCR cursor IDs, got %d", len(standardOCRCursors))
	}
	seen := make(map[uintptr]bool, len(standardOCRCursors))
	for _, id := range standardOCRCursors {
		if seen[id] {
			t.Fatalf("duplicate OCR cursor id %d", id)
		}
		seen[id] = true
	}
	for _, req := range []uintptr{32512, 32513, 32649, 32671, 32672} {
		if !seen[req] {
			t.Fatalf("expected OCR cursor id %d in standardOCRCursors", req)
		}
	}

	w, h, n := cursorMaskDimensions(0, 0)
	if w != 32 || h != 32 || n != 128 {
		t.Fatalf("default mask = %dx%d (%dB), want 32x32 (128B)", w, h, n)
	}
	w, h, n = cursorMaskDimensions(48, 48)
	if w != 48 || h != 48 || n != 288 {
		t.Fatalf("48px mask = %dx%d (%dB), want 48x48 (288B)", w, h, n)
	}
	w, h, n = cursorMaskDimensions(30, 20)
	if w != 32 || h != 20 || n != 80 {
		t.Fatalf("aligned mask = %dx%d (%dB), want 32x20 (80B)", w, h, n)
	}
	w, h, n = cursorMaskDimensions(500, 500)
	if w != 128 || h != 128 || n != 2048 {
		t.Fatalf("clamped mask = %dx%d (%dB), want 128x128 (2048B)", w, h, n)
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
