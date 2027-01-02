//go:build windows

package host

import (
	"math"
	"testing"
	"time"
)

func absInt(v int) int {
	if v < 0 {
		return -v
	}
	return v
}

func TestSingleMonitorPassthrough(t *testing.T) {
	cases := []struct {
		name           string
		ml, mt, mw, mh int
		vx, vy, vw, vh int
	}{
		{"1080p", 0, 0, 1920, 1080, 0, 0, 1920, 1080},
		{"1440p", 0, 0, 2560, 1440, 0, 0, 2560, 1440},
		{"dpi_mismatch_single", 0, 0, 1536, 864, 0, 0, 1920, 1080},
	}
	points := [][2]uint16{
		{0, 0},
		{65535, 0},
		{0, 65535},
		{65535, 65535},
		{32768, 32768},
		{12345, 54321},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for _, p := range points {
				dx, dy := mapNormToVirtualDesktop(p[0], p[1], tc.ml, tc.mt, tc.mw, tc.mh, tc.vx, tc.vy, tc.vw, tc.vh, 1)
				if dx != int32(p[0]) || dy != int32(p[1]) {
					t.Fatalf("got (%d,%d), want passthrough (%d,%d)", dx, dy, p[0], p[1])
				}
				// Reverse check using virtual screen coordinates.
				sx := int32(math.Round(float64(tc.vx) + (float64(p[0])/65535.0)*float64(tc.vw-1)))
				sy := int32(math.Round(float64(tc.vy) + (float64(p[1])/65535.0)*float64(tc.vh-1)))
				rx, ry, inside := mapScreenToMonitorNorm(sx, sy, tc.ml, tc.mt, tc.mw, tc.mh, tc.vx, tc.vy, tc.vw, tc.vh, 1)
				if !inside {
					t.Fatalf("expected point (%d,%d) inside single monitor", sx, sy)
				}
				pxBack := int(math.Round((float64(rx) / 65535.0) * float64(tc.vw-1)))
				pyBack := int(math.Round((float64(ry) / 65535.0) * float64(tc.vh-1)))
				if absInt(pxBack-(int(sx)-tc.vx)) > 1 || absInt(pyBack-(int(sy)-tc.vy)) > 1 {
					t.Fatalf("roundtrip err > 1px: orig=(%d,%d) back=(%d,%d)", sx, sy, pxBack, pyBack)
				}
			}
		})
	}
}

func TestMultiMonitorRoundTrip(t *testing.T) {
	tests := []struct {
		name           string
		ml, mt, mw, mh int
		vx, vy, vw, vh int
	}{
		{"primary_of_dual_right", 0, 0, 1920, 1080, 0, 0, 3840, 1080},
		{"secondary_right", 1920, 0, 1920, 1080, 0, 0, 3840, 1080},
		{"secondary_left_negative", -1920, 0, 1920, 1080, -1920, 0, 3840, 1080},
		{"primary_with_left_negative", 0, 0, 2560, 1440, -1920, 0, 4480, 1440},
		{"mixed_res_secondary", 2560, 180, 1920, 1080, 0, 0, 4480, 1440},
	}

	norms := [][2]uint16{
		{0, 0},
		{65535, 0},
		{0, 65535},
		{65535, 65535},
		{32768, 32768},
		{16384, 49152},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			for _, n := range norms {
				dx, dy := mapNormToVirtualDesktop(n[0], n[1], tc.ml, tc.mt, tc.mw, tc.mh, tc.vx, tc.vy, tc.vw, tc.vh, 2)
				sx := int32(math.Round(float64(tc.vx) + (float64(dx)/65535.0)*float64(tc.vw-1)))
				sy := int32(math.Round(float64(tc.vy) + (float64(dy)/65535.0)*float64(tc.vh-1)))

				expectedSX := int(math.Round(float64(tc.ml) + (float64(n[0])/65535.0)*float64(tc.mw-1)))
				expectedSY := int(math.Round(float64(tc.mt) + (float64(n[1])/65535.0)*float64(tc.mh-1)))
				if absInt(int(sx)-expectedSX) > 1 || absInt(int(sy)-expectedSY) > 1 {
					t.Fatalf("forward err > 1px: got=(%d,%d) want=(%d,%d)", sx, sy, expectedSX, expectedSY)
				}

				rx, ry, inside := mapScreenToMonitorNorm(sx, sy, tc.ml, tc.mt, tc.mw, tc.mh, tc.vx, tc.vy, tc.vw, tc.vh, 2)
				if !inside {
					t.Fatalf("expected mapped point (%d,%d) inside monitor (%d,%d,%dx%d)", sx, sy, tc.ml, tc.mt, tc.mw, tc.mh)
				}
				backSX := int(math.Round(float64(tc.ml) + (float64(rx)/65535.0)*float64(tc.mw-1)))
				backSY := int(math.Round(float64(tc.mt) + (float64(ry)/65535.0)*float64(tc.mh-1)))
				if absInt(backSX-expectedSX) > 1 || absInt(backSY-expectedSY) > 1 {
					t.Fatalf("roundtrip err > 1px: got=(%d,%d) want=(%d,%d)", backSX, backSY, expectedSX, expectedSY)
				}
			}
			// Point clearly outside target monitor should return inside=false.
			outsideX := int32(tc.ml - 50)
			if outsideX < int32(tc.vx) {
				outsideX = int32(tc.ml + tc.mw + 50)
			}
			_, _, inside := mapScreenToMonitorNorm(outsideX, int32(tc.mt+10), tc.ml, tc.mt, tc.mw, tc.mh, tc.vx, tc.vy, tc.vw, tc.vh, 2)
			if inside {
				t.Fatalf("expected outside point x=%d to return inside=false", outsideX)
			}
		})
	}
}

func TestResolveEffectiveMonCountAndVirtualDisplayMismatch(t *testing.T) {
	if got := resolveEffectiveMonCount(1, 2); got != 2 {
		t.Fatalf("expected sysMonCount=2 to override reported=1, got %d", got)
	}
	if got := resolveEffectiveMonCount(2, 1); got != 1 {
		t.Fatalf("expected sysMonCount=1 to override reported=2, got %d", got)
	}
	if got := resolveEffectiveMonCount(2, 0); got != 2 {
		t.Fatalf("expected fallback to reported=2 when sysMonCount=0, got %d", got)
	}

	// Simulate DLL reporting monCount=1 while Windows actually has 2 monitors (e.g. virtual display):
	// Primary captured monitor is 1920x1080 at (0,0), virtual desktop spans 3840x1080.
	ml, mt, mw, mh := 0, 0, 1920, 1080
	vx, vy, vw, vh := 0, 0, 3840, 1080
	effCount := resolveEffectiveMonCount(1, 2)
	if effCount != 2 {
		t.Fatalf("expected effCount=2, got %d", effCount)
	}

	for _, n := range [][2]uint16{{0, 0}, {32768, 32768}, {65535, 65535}, {49152, 16384}} {
		dx, dy := mapNormToVirtualDesktop(n[0], n[1], ml, mt, mw, mh, vx, vy, vw, vh, effCount)
		sx := int32(math.Round(float64(vx) + (float64(dx)/65535.0)*float64(vw-1)))
		sy := int32(math.Round(float64(vy) + (float64(dy)/65535.0)*float64(vh-1)))

		wantSX := int(math.Round(float64(ml) + (float64(n[0])/65535.0)*float64(mw-1)))
		wantSY := int(math.Round(float64(mt) + (float64(n[1])/65535.0)*float64(mh-1)))
		if absInt(int(sx)-wantSX) > 1 || absInt(int(sy)-wantSY) > 1 {
			t.Fatalf("forward err > 1px for %v: got=(%d,%d) want=(%d,%d)", n, sx, sy, wantSX, wantSY)
		}

		rx, ry, inside := mapScreenToMonitorNorm(sx, sy, ml, mt, mw, mh, vx, vy, vw, vh, effCount)
		if !inside {
			t.Fatalf("expected (%d,%d) inside captured monitor", sx, sy)
		}
		backSX := int(math.Round(float64(ml) + (float64(rx)/65535.0)*float64(mw-1)))
		backSY := int(math.Round(float64(mt) + (float64(ry)/65535.0)*float64(mh-1)))
		if absInt(backSX-wantSX) > 1 || absInt(backSY-wantSY) > 1 {
			t.Fatalf("roundtrip err > 1px for %v: got=(%d,%d) want=(%d,%d)", n, backSX, backSY, wantSX, wantSY)
		}
	}
}

func TestResolveASCIIKeystroke(t *testing.T) {
	cases := []struct {
		name      string
		r         rune
		vkScan    int16
		capsOn    bool
		wantVK    uint16
		wantShift bool
		wantOK    bool
	}{
		{"lower_caps_off", 'a', 0x0041, false, 0x41, false, true},
		{"lower_caps_on", 'a', 0x0041, true, 0x41, true, true},
		{"upper_caps_off", 'A', 0x0141, false, 0x41, true, true},
		{"upper_caps_on", 'A', 0x0141, true, 0x41, false, true},
		{"digit_caps_on", '1', 0x0031, true, 0x31, false, true},
		{"symbol_shift_caps_on", '!', 0x0131, true, 0x31, true, true},
		{"altgr_fallback", '@', 0x0632, false, 0, false, false},
		{"ctrl_fallback", 'a', 0x0241, false, 0, false, false},
		{"unmapped_fallback", '~', -1, false, 0, false, false},
		{"non_ascii_fallback", '中', 0x0041, false, 0, false, false},
		{"ctrl_char_fallback", '\n', 0x000D, false, 0, false, false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			vk, shift, ok := resolveASCIIKeystroke(tc.r, tc.vkScan, tc.capsOn)
			if vk != tc.wantVK || shift != tc.wantShift || ok != tc.wantOK {
				t.Fatalf("resolveASCIIKeystroke(%q, 0x%x, %v) = (0x%x, %v, %v), want (0x%x, %v, %v)",
					tc.r, uint16(tc.vkScan), tc.capsOn, vk, shift, ok, tc.wantVK, tc.wantShift, tc.wantOK)
			}
		})
	}
}

func TestInputInjectorVirtualScreenCache(t *testing.T) {
	now := time.Unix(1000, 0)
	calls := 0
	vw, vh, sysMons := 1920, 1080, 1

	inj := NewInputInjector()
	inj.nowFn = func() time.Time { return now }
	inj.virtualScreenFn = func() (int, int, int, int, int) {
		calls++
		return 0, 0, vw, vh, sysMons
	}

	// First call populates cache.
	inj.SetMonitorRect(0, 0, 1920, 1080, 1)
	if calls != 1 {
		t.Fatalf("expected 1 virtual screen query after SetMonitorRect, got %d", calls)
	}

	// Repeated queries inside TTL must reuse cached values.
	for i := 0; i < 10; i++ {
		now = now.Add(100 * time.Millisecond)
		if _, _, inside := inj.ScreenToMonitorNorm(500, 500); !inside {
			t.Fatalf("expected point inside monitor")
		}
	}
	if calls != 1 {
		t.Fatalf("expected cache hit within TTL, got %d calls", calls)
	}

	// SetMonitorRect forces immediate refresh.
	vw, vh, sysMons = 3840, 1080, 2
	inj.SetMonitorRect(1920, 0, 1920, 1080, 2)
	if calls != 2 {
		t.Fatalf("expected immediate refresh on SetMonitorRect, got %d calls", calls)
	}
	if _, _, inside := inj.ScreenToMonitorNorm(2000, 500); !inside {
		t.Fatalf("expected point inside second monitor after refresh")
	}
	if calls != 2 {
		t.Fatalf("expected no extra query right after SetMonitorRect, got %d calls", calls)
	}

	// Advancing past TTL triggers refresh automatically.
	now = now.Add(virtualScreenCacheTTL)
	vw = 4480
	if _, _, inside := inj.ScreenToMonitorNorm(2000, 500); !inside {
		t.Fatalf("expected point inside monitor after TTL refresh")
	}
	if calls != 3 {
		t.Fatalf("expected refresh after TTL expiry, got %d calls", calls)
	}
}
