package host

import "testing"

func TestLookupVK(t *testing.T) {
	cases := []struct {
		code string
		vk   uint16
		ext  bool
	}{
		{"KeyW", 0x57, false},
		{"KeyA", 0x41, false},
		{"Space", 0x20, false},
		{"Escape", 0x1B, false},
		{"Enter", 0x0D, false},
		{"ControlLeft", 0xA2, false},
		{"ControlRight", 0xA3, true},
		{"MetaLeft", 0x5B, true},
		{"ArrowUp", 0x26, true},
		{"Delete", 0x2E, true},
		{"F12", 0x7B, false},
	}
	for _, tc := range cases {
		k, ok := LookupVK(tc.code)
		if !ok {
			t.Fatalf("missing mapping for %q", tc.code)
		}
		if k.VK != tc.vk || k.Extended != tc.ext {
			t.Fatalf("%q: got %+v, want vk=0x%x ext=%v", tc.code, k, tc.vk, tc.ext)
		}
	}
	if _, ok := LookupVK("UnknownKey"); ok {
		t.Fatalf("expected unknown key to return false")
	}
}
