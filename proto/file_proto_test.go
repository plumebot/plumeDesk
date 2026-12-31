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
