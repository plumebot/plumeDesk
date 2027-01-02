//go:build windows

package host

import (
	"bytes"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"math"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows"
)

func grantPrivacyFileACL(path string) {
	sd, err := windows.SecurityDescriptorFromString("D:(A;;FA;;;SY)(A;;FA;;;BA)(A;;FR;;;BU)")
	if err != nil {
		return
	}
	dacl, _, err := sd.DACL()
	if err != nil || dacl == nil {
		return
	}
	_ = windows.SetNamedSecurityInfo(
		path,
		windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION,
		nil,
		nil,
		dacl,
		nil,
	)
}

const (
	PrivacyModeBlack = "black"
	PrivacyModeBrand = "brand"
	PrivacyModeImage = "image"

	PrivacyFitCover   = "cover"
	PrivacyFitContain = "contain"
	PrivacyFitCenter  = "center"

	MaxPrivacyImageBytes  = 4 * 1024 * 1024 // 4 MB
	maxPrivacyImageDim    = 8192
	maxPrivacyImagePixels = 33_554_432
)

func validatePrivacyImageConfig(cfg image.Config) error {
	if cfg.Width <= 0 || cfg.Height <= 0 {
		return fmt.Errorf("invalid privacy image dimensions: %dx%d", cfg.Width, cfg.Height)
	}
	if cfg.Width > maxPrivacyImageDim || cfg.Height > maxPrivacyImageDim || int64(cfg.Width)*int64(cfg.Height) > maxPrivacyImagePixels {
		return fmt.Errorf("privacy image dimensions exceed limit: %dx%d", cfg.Width, cfg.Height)
	}
	return nil
}

// PrivacyConfig describes the persisted privacy screen appearance settings on the host.
type PrivacyConfig struct {
	Mode string `json:"mode"`
	Fit  string `json:"fit"`
}

func resolvePrivacyDataDir() string {
	if pd := strings.TrimSpace(os.Getenv("ProgramData")); pd != "" {
		dir := filepath.Join(pd, "PlumeDesk")
		if err := os.MkdirAll(dir, 0755); err == nil {
			return dir
		}
	}
	if la := strings.TrimSpace(os.Getenv("LOCALAPPDATA")); la != "" {
		dir := filepath.Join(la, "PlumeDesk")
		_ = os.MkdirAll(dir, 0755)
		return dir
	}
	return os.TempDir()
}

func privacyConfigPath() string {
	return filepath.Join(resolvePrivacyDataDir(), "privacy.json")
}

func privacyImagePath() string {
	return filepath.Join(resolvePrivacyDataDir(), "privacy.img")
}

func normalizePrivacyMode(mode string) string {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case PrivacyModeBrand:
		return PrivacyModeBrand
	case PrivacyModeImage:
		return PrivacyModeImage
	default:
		return PrivacyModeBlack
	}
}

func normalizePrivacyFit(fit string) string {
	switch strings.ToLower(strings.TrimSpace(fit)) {
	case PrivacyFitContain:
		return PrivacyFitContain
	case PrivacyFitCenter:
		return PrivacyFitCenter
	default:
		return PrivacyFitCover
	}
}

// LoadPrivacyConfig reads the saved privacy screen configuration (defaults to black/cover).
func LoadPrivacyConfig() PrivacyConfig {
	cfg := PrivacyConfig{
		Mode: PrivacyModeBlack,
		Fit:  PrivacyFitCover,
	}
	raw, err := os.ReadFile(privacyConfigPath())
	if err != nil {
		return cfg
	}
	var parsed PrivacyConfig
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return cfg
	}
	cfg.Mode = normalizePrivacyMode(parsed.Mode)
	cfg.Fit = normalizePrivacyFit(parsed.Fit)
	return cfg
}

// SavePrivacyConfig persists privacy screen configuration to disk.
func SavePrivacyConfig(cfg PrivacyConfig) error {
	cfg.Mode = normalizePrivacyMode(cfg.Mode)
	cfg.Fit = normalizePrivacyFit(cfg.Fit)
	dir := resolvePrivacyDataDir()
	if err := os.MkdirAll(dir, 0755); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(privacyConfigPath(), raw, 0644); err != nil {
		return err
	}
	grantPrivacyFileACL(privacyConfigPath())
	return nil
}

// HasPrivacyImage reports whether a custom privacy image file exists on disk.
func HasPrivacyImage() bool {
	st, err := os.Stat(privacyImagePath())
	return err == nil && !st.IsDir() && st.Size() > 0
}

// SavePrivacyImageBytes validates and writes a PNG/JPEG/GIF privacy image to disk.
func SavePrivacyImageBytes(data []byte, fit string) error {
	if len(data) == 0 {
		return fmt.Errorf("empty privacy image")
	}
	if len(data) > MaxPrivacyImageBytes {
		return fmt.Errorf("privacy image exceeds %d bytes limit", MaxPrivacyImageBytes)
	}
	cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return fmt.Errorf("unsupported privacy image format: %w", err)
	}
	if err := validatePrivacyImageConfig(cfg); err != nil {
		return err
	}
	dir := resolvePrivacyDataDir()
	if err := os.MkdirAll(dir, 0755); err != nil {
		return err
	}
	tmp := privacyImagePath() + ".tmp"
	if err := os.WriteFile(tmp, data, 0644); err != nil {
		return err
	}
	if err := os.Rename(tmp, privacyImagePath()); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	grantPrivacyFileACL(privacyImagePath())
	return SavePrivacyConfig(PrivacyConfig{
		Mode: PrivacyModeImage,
		Fit:  normalizePrivacyFit(fit),
	})
}

// ClearPrivacyImage removes the saved custom image and reverts to pure black.
func ClearPrivacyImage() error {
	_ = os.Remove(privacyImagePath())
	return SavePrivacyConfig(PrivacyConfig{
		Mode: PrivacyModeBlack,
		Fit:  PrivacyFitCover,
	})
}

// loadPrivacyBitmap loads the configured privacy image decoded to top-down BGRA pixels.
func loadPrivacyBitmap(cfg PrivacyConfig) (bgra []byte, width, height int, err error) {
	if cfg.Mode != PrivacyModeImage {
		return nil, 0, 0, nil
	}
	raw, rerr := os.ReadFile(privacyImagePath())
	if rerr != nil {
		return nil, 0, 0, rerr
	}
	imgCfg, _, cerr := image.DecodeConfig(bytes.NewReader(raw))
	if cerr != nil {
		return nil, 0, 0, cerr
	}
	if err := validatePrivacyImageConfig(imgCfg); err != nil {
		return nil, 0, 0, err
	}
	src, _, derr := image.Decode(bytes.NewReader(raw))
	if derr != nil {
		return nil, 0, 0, derr
	}
	b := src.Bounds()
	w, h := b.Dx(), b.Dy()
	if w <= 0 || h <= 0 {
		return nil, 0, 0, fmt.Errorf("invalid image bounds")
	}
	// Cap giant images to 2560px max dimension so GDI paint memory stays bounded.
	const maxDim = 2560
	nw, nh := w, h
	scaled := w > maxDim || h > maxDim
	if scaled {
		scale := float64(maxDim) / float64(max(w, h))
		nw = max(1, int(math.Round(float64(w)*scale)))
		nh = max(1, int(math.Round(float64(h)*scale)))
	}
	dst := make([]byte, nw*nh*4)
	switch img := src.(type) {
	case *image.NRGBA:
		for y := 0; y < nh; y++ {
			sy := b.Min.Y + y
			if scaled {
				sy = b.Min.Y + (y*h)/nh
			}
			rowOff := (sy - img.Rect.Min.Y) * img.Stride
			for x := 0; x < nw; x++ {
				sx := b.Min.X + x
				if scaled {
					sx = b.Min.X + (x*w)/nw
				}
				si := rowOff + (sx-img.Rect.Min.X)*4
				a := uint32(img.Pix[si+3])
				di := (y*nw + x) * 4
				dst[di] = uint8((uint32(img.Pix[si+2])*a + 127) / 255)
				dst[di+1] = uint8((uint32(img.Pix[si+1])*a + 127) / 255)
				dst[di+2] = uint8((uint32(img.Pix[si])*a + 127) / 255)
				dst[di+3] = 255
			}
		}
	case *image.RGBA:
		for y := 0; y < nh; y++ {
			sy := b.Min.Y + y
			if scaled {
				sy = b.Min.Y + (y*h)/nh
			}
			rowOff := (sy - img.Rect.Min.Y) * img.Stride
			for x := 0; x < nw; x++ {
				sx := b.Min.X + x
				if scaled {
					sx = b.Min.X + (x*w)/nw
				}
				si := rowOff + (sx-img.Rect.Min.X)*4
				di := (y*nw + x) * 4
				dst[di] = img.Pix[si+2]
				dst[di+1] = img.Pix[si+1]
				dst[di+2] = img.Pix[si]
				dst[di+3] = 255
			}
		}
	default:
		for y := 0; y < nh; y++ {
			sy := b.Min.Y + y
			if scaled {
				sy = b.Min.Y + (y*h)/nh
			}
			for x := 0; x < nw; x++ {
				sx := b.Min.X + x
				if scaled {
					sx = b.Min.X + (x*w)/nw
				}
				c := color.NRGBAModel.Convert(src.At(sx, sy)).(color.NRGBA)
				off := (y*nw + x) * 4
				a := uint32(c.A)
				dst[off] = uint8((uint32(c.B)*a + 127) / 255)
				dst[off+1] = uint8((uint32(c.G)*a + 127) / 255)
				dst[off+2] = uint8((uint32(c.R)*a + 127) / 255)
				dst[off+3] = 255
			}
		}
	}
	return dst, nw, nh, nil
}

// buildBrandOverlayBGRA renders a crisp dark monochrome PlumeDesk logo card (512x512).
func buildBrandOverlayBGRA() ([]byte, int, int) {
	const size = 512
	dst := make([]byte, size*size*4)
	// Subtle dark void base #09090b
	for i := 0; i < len(dst); i += 4 {
		dst[i] = 0x0B
		dst[i+1] = 0x09
		dst[i+2] = 0x09
		dst[i+3] = 255
	}
	poly := [][2]float64{
		{16, 14}, {44, 14}, {34, 32}, {50, 32},
		{40, 50}, {14, 50}, {24, 32},
	}
	distSeg := func(px, py, x1, y1, x2, y2 float64) float64 {
		dx, dy := x2-x1, y2-y1
		l2 := dx*dx + dy*dy
		if l2 == 0 {
			return math.Hypot(px-x1, py-y1)
		}
		t := ((px-x1)*dx + (py-y1)*dy) / l2
		if t < 0 {
			t = 0
		} else if t > 1 {
			t = 1
		}
		return math.Hypot(px-(x1+t*dx), py-(y1+t*dy))
	}
	scale := 64.0 / 260.0
	ox, oy := float64(size-260)/2.0, float64(size-260)/2.0
	for y := 0; y < size; y++ {
		for x := 0; x < size; x++ {
			off := (y*size + x) * 4
			// Faint radial halo
			dr := math.Hypot(float64(x)-256, float64(y)-256)
			if dr < 240 {
				glow := (1.0 - dr/240.0) * 18.0
				dst[off] = uint8(min(255, int(dst[off])+int(glow)))
				dst[off+1] = uint8(min(255, int(dst[off+1])+int(glow)))
				dst[off+2] = uint8(min(255, int(dst[off+2])+int(glow)))
			}
			// Subtle reticle ring
			if math.Abs(dr-170) < 1.2 {
				a := (1.2 - math.Abs(dr-170)) / 1.2 * 0.22
				dst[off] = uint8(float64(dst[off])*(1-a) + 245*a)
				dst[off+1] = uint8(float64(dst[off+1])*(1-a) + 244*a)
				dst[off+2] = uint8(float64(dst[off+2])*(1-a) + 244*a)
			}
			px := (float64(x) - ox) * scale
			py := (float64(y) - oy) * scale
			if px < -4 || px > 68 || py < -4 || py > 68 {
				continue
			}
			minD := math.MaxFloat64
			for i := 0; i < len(poly); i++ {
				a, b := poly[i], poly[(i+1)%len(poly)]
				if d := distSeg(px, py, a[0], a[1], b[0], b[1]); d < minD {
					minD = d
				}
			}
			alpha := 0.0
			if minD < 2.2 {
				alpha = max(alpha, min(1.0, 2.2-minD))
			}
			dotD := math.Hypot(px-32, py-32)
			if dotD < 3.0 {
				alpha = max(alpha, min(1.0, 3.0-dotD))
			}
			if alpha > 0 {
				dst[off] = uint8(float64(dst[off])*(1-alpha) + 245*alpha)
				dst[off+1] = uint8(float64(dst[off+1])*(1-alpha) + 244*alpha)
				dst[off+2] = uint8(float64(dst[off+2])*(1-alpha) + 244*alpha)
			}
		}
	}
	return dst, size, size
}

// computeDrawRect returns the destination (dx, dy, dw, dh) rectangle inside (winW, winH)
// for a source image of (srcW, srcH) according to fit mode ("cover", "contain", "center").
func computeDrawRect(winW, winH, srcW, srcH int, fit string) (dx, dy, dw, dh int) {
	if winW <= 0 || winH <= 0 || srcW <= 0 || srcH <= 0 {
		return 0, 0, winW, winH
	}
	switch normalizePrivacyFit(fit) {
	case PrivacyFitCenter:
		dw, dh = srcW, srcH
		if dw > winW || dh > winH {
			scale := math.Min(float64(winW)/float64(srcW), float64(winH)/float64(srcH))
			dw = max(1, int(math.Round(float64(srcW)*scale)))
			dh = max(1, int(math.Round(float64(srcH)*scale)))
		}
		return (winW - dw) / 2, (winH - dh) / 2, dw, dh
	case PrivacyFitContain:
		scale := math.Min(float64(winW)/float64(srcW), float64(winH)/float64(srcH))
		dw = max(1, int(math.Round(float64(srcW)*scale)))
		dh = max(1, int(math.Round(float64(srcH)*scale)))
		return (winW - dw) / 2, (winH - dh) / 2, dw, dh
	default: // cover
		scale := math.Max(float64(winW)/float64(srcW), float64(winH)/float64(srcH))
		dw = max(1, int(math.Round(float64(srcW)*scale)))
		dh = max(1, int(math.Round(float64(srcH)*scale)))
		return (winW - dw) / 2, (winH - dh) / 2, dw, dh
	}
}
