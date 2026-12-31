//go:build windows

package host

import (
	"testing"
	"unsafe"

	"plumedesk/proto"
)

func TestViGEmStructSizesAndIOCTLs(t *testing.T) {
	if got := unsafe.Sizeof(vigemCheckVersion{}); got != 8 {
		t.Fatalf("vigemCheckVersion size = %d, want 8", got)
	}
	if got := unsafe.Sizeof(vigemPluginTarget{}); got != 16 {
		t.Fatalf("vigemPluginTarget size = %d, want 16", got)
	}
	if got := unsafe.Sizeof(vigemUnplugTarget{}); got != 8 {
		t.Fatalf("vigemUnplugTarget size = %d, want 8", got)
	}
	if got := unsafe.Sizeof(vigemWaitDeviceReady{}); got != 8 {
		t.Fatalf("vigemWaitDeviceReady size = %d, want 8", got)
	}
	if got := unsafe.Sizeof(xusbReport{}); got != 12 {
		t.Fatalf("xusbReport size = %d, want 12", got)
	}
	if got := unsafe.Sizeof(xusbSubmitReport{}); got != 20 {
		t.Fatalf("xusbSubmitReport size = %d, want 20", got)
	}

	tests := []struct {
		name string
		got  uint32
		want uint32
	}{
		{"PLUGIN_TARGET", ioctlVigemPluginTarget, 0x002AA004},
		{"UNPLUG_TARGET", ioctlVigemUnplugTarget, 0x002AA008},
		{"CHECK_VERSION", ioctlVigemCheckVersion, 0x002AA00C},
		{"WAIT_DEVICE_READY", ioctlVigemWaitDeviceReady, 0x002AA010},
		{"XUSB_SUBMIT_REPORT", ioctlXusbSubmitReport, 0x002AA80C},
	}
	for _, tc := range tests {
		if tc.got != tc.want {
			t.Fatalf("%s = 0x%08X, want 0x%08X", tc.name, tc.got, tc.want)
		}
	}
}

func TestGamepadInjectorSafeInitClose(t *testing.T) {
	gp := NewGamepadInjector()
	defer gp.Close()
	if gp.Active() {
		t.Fatalf("expected no active virtual gamepad on fresh init")
	}
	gp.Disconnect(0)
	gp.Close()
	if err := gp.Update(proto.GamepadState{Index: 0}); err != nil {
		t.Fatalf("expected Update after Close to be ignored cleanly, got %v", err)
	}
}
