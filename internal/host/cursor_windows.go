//go:build windows

package host

import "unsafe"

var (
	procGetCursorInfo = user32.NewProc("GetCursorInfo")
	procLoadCursorW   = user32.NewProc("LoadCursorW")
)

type winPoint struct {
	X int32
	Y int32
}

type cursorInfo struct {
	CbSize      uint32
	Flags       uint32
	HCursor     uintptr
	PtScreenPos winPoint
}

const cursorShowing = 0x00000001

// CursorMonitor maps standard Win32 cursor handles to CSS cursor names.
type CursorMonitor struct {
	handles map[uintptr]string
}

func NewCursorMonitor() *CursorMonitor {
	defs := []struct {
		id  uintptr
		css string
	}{
		{32512, "default"},     // IDC_ARROW
		{32513, "text"},        // IDC_IBEAM
		{32514, "wait"},        // IDC_WAIT
		{32515, "crosshair"},   // IDC_CROSS
		{32516, "n-resize"},    // IDC_UPARROW
		{32642, "nwse-resize"}, // IDC_SIZENWSE
		{32643, "nesw-resize"}, // IDC_SIZENESW
		{32644, "ew-resize"},   // IDC_SIZEWE
		{32645, "ns-resize"},   // IDC_SIZENS
		{32646, "move"},        // IDC_SIZEALL
		{32648, "not-allowed"}, // IDC_NO
		{32649, "pointer"},     // IDC_HAND
		{32650, "progress"},    // IDC_APPSTARTING
		{32651, "help"},        // IDC_HELP
	}
	m := make(map[uintptr]string, len(defs))
	for _, d := range defs {
		h, _, _ := procLoadCursorW.Call(0, d.id)
		if h != 0 {
			m[h] = d.css
		}
	}
	return &CursorMonitor{handles: m}
}

// CursorState holds the active Win32 cursor shape, visibility, and physical screen position.
type CursorState struct {
	Shape   string
	X       int32
	Y       int32
	Visible bool
	Valid   bool
}

func (c *CursorMonitor) CurrentState() CursorState {
	var ci cursorInfo
	ci.CbSize = uint32(unsafe.Sizeof(ci))
	r, _, _ := procGetCursorInfo.Call(uintptr(unsafe.Pointer(&ci)))
	if r == 0 {
		return CursorState{Shape: "default", Valid: false}
	}
	if ci.Flags&cursorShowing == 0 {
		return CursorState{
			Shape:   "none",
			X:       ci.PtScreenPos.X,
			Y:       ci.PtScreenPos.Y,
			Visible: false,
			Valid:   true,
		}
	}
	shape := "default"
	if css, ok := c.handles[ci.HCursor]; ok {
		shape = css
	}
	return CursorState{
		Shape:   shape,
		X:       ci.PtScreenPos.X,
		Y:       ci.PtScreenPos.Y,
		Visible: true,
		Valid:   true,
	}
}

func (c *CursorMonitor) CurrentShape() string {
	return c.CurrentState().Shape
}
