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
