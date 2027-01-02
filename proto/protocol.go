package proto

import (
	"encoding/binary"
	"encoding/json"
	"errors"
)

// Signaling message types exchanged over WebSocket.
const (
	MsgAuth         = "auth"
	MsgAuthOK       = "auth_ok"
	MsgAuthErr      = "auth_err"
	MsgHostRegister = "host_register"
	MsgDeviceList   = "device_list"
	MsgSessionStart = "session_start"
	MsgSessionStop  = "session_stop"
	MsgOffer        = "offer"
	MsgAnswer       = "answer"
	MsgICE          = "ice"
	MsgPing         = "ping"
	MsgPong         = "pong"
	MsgWOL          = "wol"
	MsgWOLResult    = "wol_result"
	MsgError        = "error"
)

// Roles for signaling clients.
const (
	RoleHost   = "host"
	RoleClient = "client"
)

// Operating modes.
const (
	ModeOffice = "office"
	ModeGame   = "game"
)

// Video codec identifiers negotiated via signaling.
const (
	CodecH264 = "h264"
	CodecH265 = "h265"
)

// Session purpose identifiers negotiated via MsgSessionStart.
// Empty purpose means full remote desktop control session.
const (
	SessionPurposeFile = "file"
)

// Binary input DataChannel opcodes (little-endian).
const (
	InputMouseMoveAbs byte = 0x01 // [type:1][x:uint16][y:uint16] normalized 0..65535
	InputMouseMoveRel byte = 0x02 // [type:1][dx:int16][dy:int16]
	InputMouseWheel   byte = 0x03 // [type:1][dx:int16][dy:int16]
	InputGamepad      byte = 0x04 // [type:1][index:1][buttons:u16][lt:u8][rt:u8][lx:i16][ly:i16][rx:i16][ry:i16]
	InputCursorPos    byte = 0x05 // [type:1][x:uint16][y:uint16] host -> client normalized cursor pos 0..65535
)

// InputPacketSize is the fixed byte length of binary mouse input frames.
const InputPacketSize = 5

// GamepadPacketSize is the fixed byte length of binary gamepad state frames.
const GamepadPacketSize = 14

// Standard Xbox 360 (XUSB) button bitmask constants.
const (
	XUSBButtonDpadUp        uint16 = 0x0001
	XUSBButtonDpadDown      uint16 = 0x0002
	XUSBButtonDpadLeft      uint16 = 0x0004
	XUSBButtonDpadRight     uint16 = 0x0008
	XUSBButtonStart         uint16 = 0x0010
	XUSBButtonBack          uint16 = 0x0020
	XUSBButtonLeftThumb     uint16 = 0x0040
	XUSBButtonRightThumb    uint16 = 0x0080
	XUSBButtonLeftShoulder  uint16 = 0x0100
	XUSBButtonRightShoulder uint16 = 0x0200
	XUSBButtonGuide         uint16 = 0x0400
	XUSBButtonA             uint16 = 0x1000
	XUSBButtonB             uint16 = 0x2000
	XUSBButtonX             uint16 = 0x4000
	XUSBButtonY             uint16 = 0x8000
)

// ErrInvalidInputPacket is returned when a binary input frame cannot be decoded.
var ErrInvalidInputPacket = errors.New("invalid input packet")

// ICEServer describes a STUN or TURN server sent after auth.
type ICEServer struct {
	URLs       []string `json:"urls"`
	Username   string   `json:"username,omitempty"`
	Credential string   `json:"credential,omitempty"`
}

// DeviceInfo describes an online or remembered offline host machine.
type DeviceInfo struct {
	DeviceID      string `json:"device_id"`
	DeviceName    string `json:"device_name"`
	Note          string `json:"note,omitempty"`
	Group         string `json:"group,omitempty"`
	MACAddress    string `json:"mac_address,omitempty"`
	Width         int    `json:"width"`
	Height        int    `json:"height"`
	Encoder       string `json:"encoder"`
	HEVCSupported bool   `json:"hevc_supported,omitempty"`
	Online        bool   `json:"online"`
	LastSeen      int64  `json:"last_seen,omitempty"`
	Busy          bool   `json:"busy"`
}

// SignalMsg is the JSON envelope for all WebSocket signaling messages.
type SignalMsg struct {
	Type          string          `json:"type"`
	Token         string          `json:"token,omitempty"`
	TOTP          string          `json:"totp,omitempty"`
	Role          string          `json:"role,omitempty"`
	DeviceID      string          `json:"device_id,omitempty"`
	DeviceName    string          `json:"device_name,omitempty"`
	MACAddress    string          `json:"mac_address,omitempty"`
	Width         int             `json:"width,omitempty"`
	Height        int             `json:"height,omitempty"`
	Encoder       string          `json:"encoder,omitempty"`
	HEVCSupported bool            `json:"hevc_supported,omitempty"`
	Codec         string          `json:"codec,omitempty"`
	Purpose       string          `json:"purpose,omitempty"`
	SessionID     string          `json:"session_id,omitempty"`
	TargetID      string          `json:"target_id,omitempty"`
	Force         bool            `json:"force,omitempty"`
	Code          string          `json:"code,omitempty"`
	SDP           string          `json:"sdp,omitempty"`
	Candidate     json.RawMessage `json:"candidate,omitempty"`
	Devices       []DeviceInfo    `json:"devices,omitempty"`
	ICEServers    []ICEServer     `json:"ice_servers,omitempty"`
	OK            *bool           `json:"ok,omitempty"`
	Message       string          `json:"message,omitempty"`
}

// MonitorInfo describes a physical/attached display on the host.
type MonitorInfo struct {
	Index     int    `json:"index"`
	Name      string `json:"name"`
	Width     int    `json:"width"`
	Height    int    `json:"height"`
	IsPrimary bool   `json:"is_primary"`
}

// CtrlMsg is the JSON message sent on the reliable "ctrl" DataChannel.
type CtrlMsg struct {
	Type             string        `json:"type"`
	Button           int           `json:"button,omitempty"`       // 0=left, 1=middle, 2=right
	Down             bool          `json:"down,omitempty"`         // true=press, false=release
	X                *uint16       `json:"x,omitempty"`            // optional normalized 0..65535
	Y                *uint16       `json:"y,omitempty"`            // optional normalized 0..65535
	Code             string        `json:"code,omitempty"`         // W3C KeyboardEvent.code
	Mode             string        `json:"mode,omitempty"`         // "office" | "game"
	FPS              int           `json:"fps,omitempty"`          // target fps
	BitrateKbps      int           `json:"bitrate_kbps,omitempty"` // target max bitrate in kbps
	AutoBitrate      *bool         `json:"auto_bitrate,omitempty"` // optional ABR toggle
	ActualKbps       int           `json:"actual_kbps,omitempty"`  // current ABR-adjusted bitrate
	Timestamp        int64         `json:"ts,omitempty"`           // ms epoch for ping/pong
	CurrentFPS       float64       `json:"cur_fps,omitempty"`      // reported host encode fps
	Encoder          string        `json:"encoder,omitempty"`
	Width            int           `json:"width,omitempty"`
	Height           int           `json:"height,omitempty"`
	MonitorIndex     *int          `json:"monitor_index,omitempty"`
	ScaleHeight      *int          `json:"scale_height,omitempty"`
	Monitors         []MonitorInfo `json:"monitors,omitempty"`
	LossPct          float64       `json:"loss_pct,omitempty"`
	JitterMs         float64       `json:"jitter_ms,omitempty"`
	RTTMs            int           `json:"rtt_ms,omitempty"`
	Cursor           string        `json:"cursor,omitempty"`
	Codec            string        `json:"codec,omitempty"`
	HEVCSupported    *bool         `json:"hevc_supported,omitempty"`
	AudioEnabled     *bool         `json:"audio_enabled,omitempty"`
	AudioAvailable   *bool         `json:"audio_available,omitempty"`
	GamepadAvailable *bool         `json:"gamepad_available,omitempty"`
	GamepadActive    *bool         `json:"gamepad_active,omitempty"`
	GamepadIndex     *int          `json:"gamepad_index,omitempty"`
	Action           string        `json:"action,omitempty"`          // "lock" | "sleep" | "restart" | "shutdown"
	PrivacyEnabled   *bool         `json:"privacy_enabled,omitempty"` // hide physical screen while streaming
	PrivacyMode      string        `json:"privacy_mode,omitempty"`    // "black" | "brand" | "image"
	PrivacyFit       string        `json:"privacy_fit,omitempty"`     // "cover" | "contain" | "center"
	PrivacyHasImage  *bool         `json:"privacy_has_image,omitempty"`
	PrivacyImageB64  string        `json:"privacy_image_b64,omitempty"` // chunked base64 PNG/JPEG/GIF
	PrivacySeq       int           `json:"privacy_seq,omitempty"`       // 0-based chunk index
	PrivacyTotal     int           `json:"privacy_total,omitempty"`     // total chunks
	PrivacyClear     bool          `json:"privacy_clear,omitempty"`     // clear saved image & revert to black
	VirtualDisplay   *bool         `json:"virtual_display,omitempty"`   // true if host detects a virtual display adapter
	Restore          bool          `json:"restore,omitempty"`           // restore original monitor resolution
	Auto             bool          `json:"auto,omitempty"`              // true when clipboard_data is auto-pushed
	Text             string        `json:"text,omitempty"`              // clipboard text or typed text
	OK               *bool         `json:"ok,omitempty"`
	Message          string        `json:"message,omitempty"`
	ScreenLocked     *bool         `json:"screen_locked,omitempty"`
	UnlockConfigured *bool         `json:"unlock_configured,omitempty"`
	AutoUnlock       *bool         `json:"auto_unlock,omitempty"`
	SecureDesktopOK  *bool         `json:"secure_desktop_ok,omitempty"`
	Save             bool          `json:"save,omitempty"`
	Clear            bool          `json:"clear,omitempty"`
}

// Reliable control channel message types.
const (
	CtrlMouseBtn          = "mouse_btn"
	CtrlMouseMove         = "mouse_move"
	CtrlKey               = "key"
	CtrlMode              = "mode"
	CtrlDisplay           = "display"
	CtrlClientStats       = "client_stats"
	CtrlCursor            = "cursor"
	CtrlAudio             = "audio"
	CtrlGamepadDisconnect = "gamepad_disconnect"
	CtrlPower             = "power"
	CtrlPrivacy           = "privacy"
	CtrlPrivacyImage      = "privacy_image"
	CtrlMatchRes          = "match_res"
	CtrlRequestIDR        = "request_idr"
	CtrlPing              = "ping"
	CtrlPong              = "pong"
	CtrlClipboardSet      = "clipboard_set"
	CtrlClipboardGet      = "clipboard_get"
	CtrlClipboardDat      = "clipboard_data"
	CtrlTypeText          = "type_text"
	CtrlUnlockConfig      = "unlock_config"
	CtrlUnlockNow         = "unlock_now"
	CtrlUnlockResult      = "unlock_result"
	CtrlSAS               = "sas"
)

// GamepadState holds the normalized state of an Xbox 360 compatible controller.
type GamepadState struct {
	Index        uint8
	Buttons      uint16
	LeftTrigger  uint8
	RightTrigger uint8
	ThumbLX      int16
	ThumbLY      int16
	ThumbRX      int16
	ThumbRY      int16
}

// InputPacket represents a decoded binary input frame.
type InputPacket struct {
	Type    byte
	AbsX    uint16
	AbsY    uint16
	DX      int16
	DY      int16
	Gamepad GamepadState
}

// EncodeMouseMoveAbs encodes an absolute normalized mouse move packet.
func EncodeMouseMoveAbs(x, y uint16) [InputPacketSize]byte {
	var b [InputPacketSize]byte
	b[0] = InputMouseMoveAbs
	binary.LittleEndian.PutUint16(b[1:3], x)
	binary.LittleEndian.PutUint16(b[3:5], y)
	return b
}

// EncodeMouseMoveRel encodes a relative mouse move packet.
func EncodeMouseMoveRel(dx, dy int16) [InputPacketSize]byte {
	var b [InputPacketSize]byte
	b[0] = InputMouseMoveRel
	binary.LittleEndian.PutUint16(b[1:3], uint16(dx))
	binary.LittleEndian.PutUint16(b[3:5], uint16(dy))
	return b
}

// EncodeMouseWheel encodes a mouse wheel scroll packet.
func EncodeMouseWheel(dx, dy int16) [InputPacketSize]byte {
	var b [InputPacketSize]byte
	b[0] = InputMouseWheel
	binary.LittleEndian.PutUint16(b[1:3], uint16(dx))
	binary.LittleEndian.PutUint16(b[3:5], uint16(dy))
	return b
}

// EncodeCursorPos encodes a normalized host cursor position packet sent over the unreliable input channel.
func EncodeCursorPos(x, y uint16) [InputPacketSize]byte {
	var b [InputPacketSize]byte
	b[0] = InputCursorPos
	binary.LittleEndian.PutUint16(b[1:3], x)
	binary.LittleEndian.PutUint16(b[3:5], y)
	return b
}

// EncodeGamepadState encodes a 14-byte Xbox 360 gamepad state frame.
func EncodeGamepadState(st GamepadState) [GamepadPacketSize]byte {
	var b [GamepadPacketSize]byte
	b[0] = InputGamepad
	b[1] = st.Index
	binary.LittleEndian.PutUint16(b[2:4], st.Buttons)
	b[4] = st.LeftTrigger
	b[5] = st.RightTrigger
	binary.LittleEndian.PutUint16(b[6:8], uint16(st.ThumbLX))
	binary.LittleEndian.PutUint16(b[8:10], uint16(st.ThumbLY))
	binary.LittleEndian.PutUint16(b[10:12], uint16(st.ThumbRX))
	binary.LittleEndian.PutUint16(b[12:14], uint16(st.ThumbRY))
	return b
}

// DecodeInputPacket decodes a 5-byte mouse frame or 14-byte gamepad frame.
func DecodeInputPacket(data []byte) (InputPacket, error) {
	if len(data) == GamepadPacketSize && data[0] == InputGamepad {
		return InputPacket{
			Type: InputGamepad,
			Gamepad: GamepadState{
				Index:        data[1],
				Buttons:      binary.LittleEndian.Uint16(data[2:4]),
				LeftTrigger:  data[4],
				RightTrigger: data[5],
				ThumbLX:      int16(binary.LittleEndian.Uint16(data[6:8])),
				ThumbLY:      int16(binary.LittleEndian.Uint16(data[8:10])),
				ThumbRX:      int16(binary.LittleEndian.Uint16(data[10:12])),
				ThumbRY:      int16(binary.LittleEndian.Uint16(data[12:14])),
			},
		}, nil
	}
	if len(data) != InputPacketSize {
		return InputPacket{}, ErrInvalidInputPacket
	}
	p := InputPacket{Type: data[0]}
	switch p.Type {
	case InputMouseMoveAbs, InputCursorPos:
		p.AbsX = binary.LittleEndian.Uint16(data[1:3])
		p.AbsY = binary.LittleEndian.Uint16(data[3:5])
		return p, nil
	case InputMouseMoveRel, InputMouseWheel:
		p.DX = int16(binary.LittleEndian.Uint16(data[1:3]))
		p.DY = int16(binary.LittleEndian.Uint16(data[3:5]))
		return p, nil
	default:
		return InputPacket{}, ErrInvalidInputPacket
	}
}
