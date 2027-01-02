package proto

import (
	"bytes"
	"encoding/json"
	"testing"
)

func TestFileChunkRoundTrip(t *testing.T) {
	payload := bytes.Repeat([]byte("plume"), 100)
	frame, err := EncodeFileChunk("up_1234", payload)
	if err != nil {
		t.Fatalf("encode chunk: %v", err)
	}
	id, got, err := DecodeFileChunk(frame)
	if err != nil {
		t.Fatalf("decode chunk: %v", err)
	}
	if id != "up_1234" {
		t.Fatalf("expected id up_1234, got %q", id)
	}
	if !bytes.Equal(got, payload) {
		t.Fatalf("payload mismatch")
	}

	if _, err := EncodeFileChunk("", payload); err == nil {
		t.Fatalf("expected error on empty id")
	}
	if _, _, err := DecodeFileChunk([]byte{0x05, 'a', 'b'}); err == nil {
		t.Fatalf("expected error on truncated chunk")
	}
}

func TestEncodeFileChunkInto(t *testing.T) {
	payload := []byte("hello world chunk")
	buf := make([]byte, 0, 128)
	out, err := EncodeFileChunkInto(buf, "dl_42", payload)
	if err != nil {
		t.Fatalf("EncodeFileChunkInto failed: %v", err)
	}
	// Must reuse backing array when capacity is sufficient.
	if &out[0] != &buf[:1][0] {
		t.Fatalf("expected EncodeFileChunkInto to reuse destination backing array")
	}
	id, got, err := DecodeFileChunk(out)
	if err != nil {
		t.Fatalf("DecodeFileChunk failed: %v", err)
	}
	if id != "dl_42" || !bytes.Equal(got, payload) {
		t.Fatalf("decoded mismatch: id=%q payload=%q", id, got)
	}
	// Verify returned slice shares backing memory with input.
	out[len(out)-1] = 'X'
	if got[len(got)-1] != 'X' {
		t.Fatalf("expected decoded payload to share backing memory with frame")
	}

	// Must grow seamlessly when dst capacity is too small.
	small := make([]byte, 0, 2)
	out2, err := EncodeFileChunkInto(small, "dl_42", payload)
	if err != nil {
		t.Fatalf("EncodeFileChunkInto small buf failed: %v", err)
	}
	id2, got2, err := DecodeFileChunk(out2)
	if err != nil || id2 != "dl_42" || !bytes.Equal(got2, payload) {
		t.Fatalf("decoded grown buf mismatch: id=%q payload=%q err=%v", id2, got2, err)
	}

	// Invalid ID length.
	if _, err := EncodeFileChunkInto(buf, "", payload); err == nil {
		t.Fatalf("expected error on empty id")
	}
	longID := string(bytes.Repeat([]byte{'a'}, 256))
	if _, err := EncodeFileChunkInto(buf, longID, payload); err == nil {
		t.Fatalf("expected error on >255 byte id")
	}
}

func TestFileMsgJSON(t *testing.T) {
	msg := FileMsg{
		Type: FileListResp,
		Path: `C:\Users\demo\Desktop`,
		Entries: []FileEntry{
			{Name: "doc.txt", Path: `C:\Users\demo\Desktop\doc.txt`, IsDir: false, Size: 42, ModTime: 1700000000},
		},
		Shortcuts: []FileShortcut{
			{Name: "桌面", Path: `C:\Users\demo\Desktop`},
		},
	}
	raw, err := json.Marshal(msg)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var got FileMsg
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if got.Type != FileListResp || len(got.Entries) != 1 || got.Entries[0].Size != 42 || len(got.Shortcuts) != 1 {
		t.Fatalf("unexpected msg: %+v", got)
	}
}
