package proto

import (
	"encoding/json"
	"testing"
)

func TestInputPacketRoundTrip(t *testing.T) {
	abs := EncodeMouseMoveAbs(12345, 54321)
	p, err := DecodeInputPacket(abs[:])
	if err != nil {
		t.Fatalf("decode abs failed: %v", err)
	}
	if p.Type != InputMouseMoveAbs || p.AbsX != 12345 || p.AbsY != 54321 {
		t.Fatalf("unexpected abs packet: %+v", p)
	}

	rel := EncodeMouseMoveRel(-120, 45)
	p, err = DecodeInputPacket(rel[:])
	if err != nil {
		t.Fatalf("decode rel failed: %v", err)
	}
	if p.Type != InputMouseMoveRel || p.DX != -120 || p.DY != 45 {
		t.Fatalf("unexpected rel packet: %+v", p)
	}

	whl := EncodeMouseWheel(0, -120)
	p, err = DecodeInputPacket(whl[:])
	if err != nil {
		t.Fatalf("decode wheel failed: %v", err)
	}
	if p.Type != InputMouseWheel || p.DX != 0 || p.DY != -120 {
		t.Fatalf("unexpected wheel packet: %+v", p)
	}

	cur := EncodeCursorPos(22222, 44444)
	p, err = DecodeInputPacket(cur[:])
	if err != nil {
		t.Fatalf("decode cursor pos failed: %v", err)
	}
	if p.Type != InputCursorPos || p.AbsX != 22222 || p.AbsY != 44444 {
		t.Fatalf("unexpected cursor pos packet: %+v", p)
	}

	if _, err := DecodeInputPacket([]byte{0x01, 0x02}); err == nil {
		t.Fatalf("expected error on short packet")
	}
	if _, err := DecodeInputPacket([]byte{0xff, 0, 0, 0, 0}); err == nil {
		t.Fatalf("expected error on unknown opcode")
	}

	gp := GamepadState{
		Index:        2,
		Buttons:      XUSBButtonA | XUSBButtonLeftShoulder | XUSBButtonDpadUp | XUSBButtonGuide,
		LeftTrigger:  200,
		RightTrigger: 55,
		ThumbLX:      -32768,
		ThumbLY:      32767,
		ThumbRX:      -1234,
		ThumbRY:      5678,
	}
	gpRaw := EncodeGamepadState(gp)
	gpPkt, err := DecodeInputPacket(gpRaw[:])
	if err != nil {
		t.Fatalf("decode gamepad failed: %v", err)
	}
	if gpPkt.Type != InputGamepad || gpPkt.Gamepad != gp {
		t.Fatalf("gamepad mismatch: got %+v want %+v", gpPkt.Gamepad, gp)
	}
	if _, err := DecodeInputPacket(gpRaw[:10]); err == nil {
		t.Fatalf("expected error on truncated gamepad packet")
	}
}

func TestSignalAndCtrlJSON(t *testing.T) {
	okFlag := true
	msg := SignalMsg{
		Type:          MsgHostRegister,
		TOTP:          "123456",
		DeviceID:      "dev-1",
		DeviceName:    "MyPC",
		MACAddress:    "AA:BB:CC:DD:EE:FF",
		Width:         1920,
		Height:        1080,
		Encoder:       "NVENC H.264",
		HEVCSupported: true,
		Codec:         CodecH265,
		Purpose:       SessionPurposeFile,
		OK:            &okFlag,
		Devices: []DeviceInfo{
			{DeviceID: "dev-1", DeviceName: "MyPC", Online: true, MACAddress: "AA:BB:CC:DD:EE:FF", Note: "Home"},
		},
	}
	raw, err := json.Marshal(msg)
	if err != nil {
		t.Fatalf("marshal signal: %v", err)
	}
	var got SignalMsg
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("unmarshal signal: %v", err)
	}
	if got.DeviceID != "dev-1" || got.Width != 1920 || got.Encoder != "NVENC H.264" || !got.HEVCSupported || got.Codec != CodecH265 || got.Purpose != SessionPurposeFile {
		t.Fatalf("signal mismatch: %+v", got)
	}
	if got.TOTP != "123456" || got.MACAddress != "AA:BB:CC:DD:EE:FF" || got.OK == nil || !*got.OK {
		t.Fatalf("signal m4 fields mismatch: %+v", got)
	}
	if len(got.Devices) != 1 || !got.Devices[0].Online || got.Devices[0].Note != "Home" {
		t.Fatalf("device info m4 fields mismatch: %+v", got.Devices)
	}

	x, y := uint16(1000), uint16(2000)
	ctrl := CtrlMsg{Type: CtrlMouseBtn, Button: 0, Down: true, X: &x, Y: &y}
	raw, err = json.Marshal(ctrl)
	if err != nil {
		t.Fatalf("marshal ctrl: %v", err)
	}
	var gotCtrl CtrlMsg
	if err := json.Unmarshal(raw, &gotCtrl); err != nil {
		t.Fatalf("unmarshal ctrl: %v", err)
	}
	if gotCtrl.X == nil || *gotCtrl.X != 1000 || !gotCtrl.Down {
		t.Fatalf("ctrl mismatch: %+v", gotCtrl)
	}

	mv := CtrlMsg{Type: CtrlMouseMove, X: &x, Y: &y}
	raw, err = json.Marshal(mv)
	if err != nil {
		t.Fatalf("marshal mouse_move: %v", err)
	}
	var gotMv CtrlMsg
	if err := json.Unmarshal(raw, &gotMv); err != nil {
		t.Fatalf("unmarshal mouse_move: %v", err)
	}
	if gotMv.Type != CtrlMouseMove || gotMv.X == nil || *gotMv.X != 1000 || gotMv.Y == nil || *gotMv.Y != 2000 {
		t.Fatalf("mouse_move mismatch: %+v", gotMv)
	}

	monIdx, scaleH, abrOn := 1, 1080, true
	audioOn, audioAvail := true, true
	hevcAvail, padAvail, padActive, padIdx := true, true, true, 1
	privOn, vddAvail := true, true
	extCtrl := CtrlMsg{
		Type:             CtrlDisplay,
		MonitorIndex:     &monIdx,
		ScaleHeight:      &scaleH,
		AutoBitrate:      &abrOn,
		AudioEnabled:     &audioOn,
		AudioAvailable:   &audioAvail,
		Codec:            CodecH265,
		HEVCSupported:    &hevcAvail,
		GamepadAvailable: &padAvail,
		GamepadActive:    &padActive,
		GamepadIndex:     &padIdx,
		Action:           "lock",
		PrivacyEnabled:   &privOn,
		VirtualDisplay:   &vddAvail,
		Restore:          true,
		ActualKbps:       3200,
		LossPct:          1.25,
		JitterMs:         12.5,
		RTTMs:            38,
		Cursor:           "text",
		Monitors: []MonitorInfo{
			{Index: 0, Name: "显示器 1 (主屏)", Width: 2560, Height: 1600, IsPrimary: true},
			{Index: 1, Name: "显示器 2", Width: 1920, Height: 1080, IsPrimary: false},
		},
	}
	raw, err = json.Marshal(extCtrl)
	if err != nil {
		t.Fatalf("marshal ext ctrl: %v", err)
	}
	var gotExt CtrlMsg
	if err := json.Unmarshal(raw, &gotExt); err != nil {
		t.Fatalf("unmarshal ext ctrl: %v", err)
	}
	if gotExt.MonitorIndex == nil || *gotExt.MonitorIndex != 1 {
		t.Fatalf("monitor_index mismatch: %+v", gotExt)
	}
	if gotExt.ScaleHeight == nil || *gotExt.ScaleHeight != 1080 {
		t.Fatalf("scale_height mismatch: %+v", gotExt)
	}
	if gotExt.AutoBitrate == nil || !*gotExt.AutoBitrate {
		t.Fatalf("auto_bitrate mismatch: %+v", gotExt)
	}
	if gotExt.AudioEnabled == nil || !*gotExt.AudioEnabled || gotExt.AudioAvailable == nil || !*gotExt.AudioAvailable {
		t.Fatalf("audio flags mismatch: %+v", gotExt)
	}
	if gotExt.Codec != CodecH265 || gotExt.HEVCSupported == nil || !*gotExt.HEVCSupported {
		t.Fatalf("codec fields mismatch: %+v", gotExt)
	}
	if gotExt.GamepadAvailable == nil || !*gotExt.GamepadAvailable || gotExt.GamepadActive == nil || !*gotExt.GamepadActive || gotExt.GamepadIndex == nil || *gotExt.GamepadIndex != 1 {
		t.Fatalf("gamepad fields mismatch: %+v", gotExt)
	}
	if gotExt.Action != "lock" || gotExt.PrivacyEnabled == nil || !*gotExt.PrivacyEnabled || gotExt.VirtualDisplay == nil || !*gotExt.VirtualDisplay || !gotExt.Restore {
		t.Fatalf("m4 ctrl fields mismatch: %+v", gotExt)
	}
	if gotExt.ActualKbps != 3200 || gotExt.LossPct != 1.25 || gotExt.Cursor != "text" || len(gotExt.Monitors) != 2 {
		t.Fatalf("extended ctrl fields mismatch: %+v", gotExt)
	}
}
