//go:build ignore

package main

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"math"
	"os"
	"path/filepath"
)

type pt struct {
	x, y float64
}

func distToSegment(px, py, x1, y1, x2, y2 float64) float64 {
	dx := x2 - x1
	dy := y2 - y1
	lenSq := dx*dx + dy*dy
	if lenSq == 0 {
		return math.Hypot(px-x1, py-y1)
	}
	t := ((px-x1)*dx + (py-y1)*dy) / lenSq
	if t < 0 {
		t = 0
	} else if t > 1 {
		t = 1
	}
	projX := x1 + t*dx
	projY := y1 + t*dy
	return math.Hypot(px-projX, py-projY)
}

func roundRectSDF(px, py, cx, cy, hw, hh, r float64) float64 {
	qx := math.Abs(px-cx) - hw + r
	qy := math.Abs(py-cy) - hh + r
	ox := math.Max(qx, 0)
	oy := math.Max(qy, 0)
	return math.Hypot(ox, oy) + math.Min(math.Max(qx, qy), 0) - r
}

func blend(dst color.NRGBA, src color.NRGBA, alpha float64) color.NRGBA {
	if alpha <= 0 {
		return dst
	}
	if alpha > 1 {
		alpha = 1
	}
	a := alpha * float64(src.A) / 255.0
	inv := 1.0 - a
	outA := a + float64(dst.A)/255.0*inv
	if outA <= 0 {
		return color.NRGBA{}
	}
	r := (float64(src.R)*a + float64(dst.R)/255.0*float64(dst.A)*inv) / outA
	g := (float64(src.G)*a + float64(dst.G)/255.0*float64(dst.A)*inv) / outA
	b := (float64(src.B)*a + float64(dst.B)/255.0*float64(dst.A)*inv) / outA
	return color.NRGBA{
		R: uint8(math.Round(math.Max(0, math.Min(255, r)))),
		G: uint8(math.Round(math.Max(0, math.Min(255, g)))),
		B: uint8(math.Round(math.Max(0, math.Min(255, b)))),
		A: uint8(math.Round(math.Max(0, math.Min(255, outA*255.0)))),
	}
}

func clamp01(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}

// Renders the PlumeDesk monochrome geometric icon (matching frontend/public/icon.svg) at size x size.
func renderIcon(size int) *image.NRGBA {
	img := image.NewNRGBA(image.Rect(0, 0, size, size))
	bg := color.NRGBA{R: 0x09, G: 0x09, B: 0x0B, A: 0xFF}
	fg := color.NRGBA{R: 0xF4, G: 0xF4, B: 0xF5, A: 0xFF}
	border := color.NRGBA{R: 0xF4, G: 0xF4, B: 0xF5, A: 0x42}

	poly := []pt{
		{16, 14}, {44, 14}, {34, 32}, {50, 32},
		{40, 50}, {14, 50}, {24, 32},
	}

	const ss = 4 // 4x4 supersampling for crisp edges across all sizes
	scale := 64.0 / float64(size)
	strokeHalf := 1.65
	if size <= 24 {
		strokeHalf = 2.25
	} else if size <= 32 {
		strokeHalf = 1.95
	}

	for y := 0; y < size; y++ {
		for x := 0; x < size; x++ {
			var accR, accG, accB, accA float64
			for sy := 0; sy < ss; sy++ {
				for sx := 0; sx < ss; sx++ {
					px := (float64(x) + (float64(sx)+0.5)/ss) * scale
					py := (float64(y) + (float64(sy)+0.5)/ss) * scale

					c := color.NRGBA{}
					// Outer rounded square background
					dOuter := roundRectSDF(px, py, 32, 32, 31, 31, 8.5)
					if dOuter < 0.5 {
						c = blend(c, bg, clamp01(0.5-dOuter))
					}

					// Subtle inner CAD border
					dInner := roundRectSDF(px, py, 32, 32, 27.5, 27.5, 5.0)
					if size >= 24 && math.Abs(dInner) < 1.1 {
						c = blend(c, border, clamp01(1.1-math.Abs(dInner)))
					}

					// Polygon stroke
					minDist := math.MaxFloat64
					for i := 0; i < len(poly); i++ {
						a := poly[i]
						b := poly[(i+1)%len(poly)]
						d := distToSegment(px, py, a.x, a.y, b.x, b.y)
						if d < minDist {
							minDist = d
						}
					}
					if minDist < strokeHalf+0.5 {
						c = blend(c, fg, clamp01(strokeHalf+0.5-minDist))
					}

					// Center accent dot
					dDot := math.Hypot(px-32, py-32)
					dotR := 2.7
					if size <= 24 {
						dotR = 3.2
					}
					if dDot < dotR+0.5 {
						c = blend(c, fg, clamp01(dotR+0.5-dDot))
					}

					accR += float64(c.R)
					accG += float64(c.G)
					accB += float64(c.B)
					accA += float64(c.A)
				}
			}
			n := float64(ss * ss)
			img.SetNRGBA(x, y, color.NRGBA{
				R: uint8(math.Round(accR / n)),
				G: uint8(math.Round(accG / n)),
				B: uint8(math.Round(accB / n)),
				A: uint8(math.Round(accA / n)),
			})
		}
	}
	return img
}

func encodeBMPDIB(img *image.NRGBA) []byte {
	w := img.Bounds().Dx()
	h := img.Bounds().Dy()
	var buf bytes.Buffer

	// BITMAPINFOHEADER (40 bytes)
	_ = binary.Write(&buf, binary.LittleEndian, uint32(40))
	_ = binary.Write(&buf, binary.LittleEndian, int32(w))
	_ = binary.Write(&buf, binary.LittleEndian, int32(h*2)) // XOR + AND height
	_ = binary.Write(&buf, binary.LittleEndian, uint16(1))  // planes
	_ = binary.Write(&buf, binary.LittleEndian, uint16(32)) // bitCount
	_ = binary.Write(&buf, binary.LittleEndian, uint32(0))  // BI_RGB
	maskStride := ((w + 31) / 32) * 4
	imageSize := uint32(w*h*4 + maskStride*h)
	_ = binary.Write(&buf, binary.LittleEndian, imageSize)
	_ = binary.Write(&buf, binary.LittleEndian, int32(0))
	_ = binary.Write(&buf, binary.LittleEndian, int32(0))
	_ = binary.Write(&buf, binary.LittleEndian, uint32(0))
	_ = binary.Write(&buf, binary.LittleEndian, uint32(0))

	// XOR bitmap: bottom-up BGRA
	for y := h - 1; y >= 0; y-- {
		for x := 0; x < w; x++ {
			c := img.NRGBAAt(x, y)
			buf.Write([]byte{c.B, c.G, c.R, c.A})
		}
	}
	// AND mask (1 bit per pixel, bottom-up, row padded to 4 bytes)
	for y := h - 1; y >= 0; y-- {
		row := make([]byte, maskStride)
		for x := 0; x < w; x++ {
			if img.NRGBAAt(x, y).A < 128 {
				row[x/8] |= 1 << (7 - (x % 8))
			}
		}
		buf.Write(row)
	}
	return buf.Bytes()
}

func encodePNG(img *image.NRGBA) []byte {
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		panic(err)
	}
	return buf.Bytes()
}

func main() {
	outPath := filepath.Join("clients", "pc", "icon.ico")
	if len(os.Args) > 1 && os.Args[1] != "" {
		outPath = os.Args[1]
	}
	sizes := []int{16, 24, 32, 48, 64, 128, 256}
	payloads := make([][]byte, len(sizes))
	for i, s := range sizes {
		img := renderIcon(s)
		if s >= 128 {
			payloads[i] = encodePNG(img)
		} else {
			payloads[i] = encodeBMPDIB(img)
		}
	}

	var buf bytes.Buffer
	// ICONDIR
	_ = binary.Write(&buf, binary.LittleEndian, uint16(0))
	_ = binary.Write(&buf, binary.LittleEndian, uint16(1))
	_ = binary.Write(&buf, binary.LittleEndian, uint16(len(sizes)))

	offset := uint32(6 + 16*len(sizes))
	for i, s := range sizes {
		dim := byte(s)
		if s >= 256 {
			dim = 0
		}
		buf.WriteByte(dim)                                              // bWidth
		buf.WriteByte(dim)                                              // bHeight
		buf.WriteByte(0)                                                // bColorCount
		buf.WriteByte(0)                                                // bReserved
		_ = binary.Write(&buf, binary.LittleEndian, uint16(1))          // wPlanes
		_ = binary.Write(&buf, binary.LittleEndian, uint16(32))         // wBitCount
		_ = binary.Write(&buf, binary.LittleEndian, uint32(len(payloads[i])))
		_ = binary.Write(&buf, binary.LittleEndian, offset)
		offset += uint32(len(payloads[i]))
	}
	for _, p := range payloads {
		buf.Write(p)
	}

	if err := os.MkdirAll(filepath.Dir(outPath), 0755); err != nil {
		panic(err)
	}
	if err := os.WriteFile(outPath, buf.Bytes(), 0644); err != nil {
		panic(err)
	}
	fmt.Printf("Generated %s (%d bytes, sizes=%v)\n", outPath, buf.Len(), sizes)
}
