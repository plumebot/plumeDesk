package host

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"plumedesk/proto"
)

type mockFileTransport struct {
	mu       sync.Mutex
	texts    []proto.FileMsg
	chunks   [][]byte
	textCh   chan proto.FileMsg
	bufBytes atomic.Uint64
	waited   atomic.Int32
}

func newMockFileTransport() *mockFileTransport {
	return &mockFileTransport{textCh: make(chan proto.FileMsg, 64)}
}

func (m *mockFileTransport) SendText(s string) error {
	var msg proto.FileMsg
	_ = json.Unmarshal([]byte(s), &msg)
	m.mu.Lock()
	m.texts = append(m.texts, msg)
	m.mu.Unlock()
	m.textCh <- msg
	return nil
}

func (m *mockFileTransport) SendBinary(b []byte) error {
	cp := make([]byte, len(b))
	copy(cp, b)
	m.mu.Lock()
	m.chunks = append(m.chunks, cp)
	m.mu.Unlock()
	return nil
}

func (m *mockFileTransport) BufferedAmount() uint64 {
	return m.bufBytes.Load()
}

func (m *mockFileTransport) WaitLowBuffer(cancel <-chan struct{}) bool {
	m.waited.Add(1)
	m.bufBytes.Store(0)
	select {
	case <-cancel:
		return false
	default:
		return true
	}
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return b
}

func TestFileManagerUploadDownloadAndBackpressure(t *testing.T) {
	dir := t.TempDir()
	tr := newMockFileTransport()
	fm := NewFileManager(tr, dir)
	defer fm.Close()

	// Create 2.2 MB random payload.
	payload := make([]byte, 2*1024*1024+200*1024)
	if _, err := rand.Read(payload); err != nil {
		t.Fatalf("rand: %v", err)
	}
	sumArr := sha256.Sum256(payload)
	wantSHA := hex.EncodeToString(sumArr[:])

	// 1. Upload with traversal attempt in filename.
	fm.HandleText(mustJSON(t, proto.FileMsg{
		Type: proto.FileUploadMeta,
		ID:   "up1",
		Dir:  dir,
		Name: `..\..\evil\big.bin`,
		Size: int64(len(payload)),
	}))
	ack := <-tr.textCh
	if ack.Type != proto.FileUploadAck || !ack.OK {
		t.Fatalf("expected upload ack, got %+v", ack)
	}
	for off := 0; off < len(payload); off += proto.FileChunkPayloadSize {
		end := off + proto.FileChunkPayloadSize
		if end > len(payload) {
			end = len(payload)
		}
		frame, err := proto.EncodeFileChunk("up1", payload[off:end])
		if err != nil {
			t.Fatalf("encode chunk: %v", err)
		}
		fm.HandleBinary(frame)
	}
	fm.HandleText(mustJSON(t, proto.FileMsg{
		Type:   proto.FileUploadDone,
		ID:     "up1",
		SHA256: wantSHA,
	}))
	res := <-tr.textCh
	if res.Type != proto.FileResult || !res.OK || res.SHA256 != wantSHA {
		t.Fatalf("unexpected upload result: %+v", res)
	}
	if filepath.Dir(res.SavedPath) != dir || filepath.Base(res.SavedPath) != "big.bin" {
		t.Fatalf("filename sanitization failed: %q", res.SavedPath)
	}

	// 2. Download with simulated high buffer to trigger backpressure wait.
	tr.bufBytes.Store(fileHighWaterMark + 128)
	fm.HandleText(mustJSON(t, proto.FileMsg{
		Type: proto.FileDownloadReq,
		ID:   "dl1",
		Path: res.SavedPath,
	}))

	var gotDone proto.FileMsg
	deadline := time.After(5 * time.Second)
	for gotDone.Type == "" {
		select {
		case msg := <-tr.textCh:
			if msg.Type == proto.FileDownloadDone || msg.Type == proto.FileResult {
				gotDone = msg
			}
		case <-deadline:
			t.Fatalf("timeout waiting for download done")
		}
	}
	if gotDone.Type != proto.FileDownloadDone || !gotDone.OK || gotDone.SHA256 != wantSHA {
		t.Fatalf("unexpected download done: %+v", gotDone)
	}
	if tr.waited.Load() == 0 {
		t.Fatalf("expected backpressure WaitLowBuffer to be called")
	}

	// Reassemble downloaded chunks and verify SHA-256.
	h := sha256.New()
	tr.mu.Lock()
	for _, raw := range tr.chunks {
		id, chunk, err := proto.DecodeFileChunk(raw)
		if err != nil || id != "dl1" {
			tr.mu.Unlock()
			t.Fatalf("invalid download chunk id=%q err=%v", id, err)
		}
		_, _ = h.Write(chunk)
	}
	tr.mu.Unlock()
	if got := hex.EncodeToString(h.Sum(nil)); got != wantSHA {
		t.Fatalf("download SHA mismatch: want=%s got=%s", wantSHA, got)
	}
}

func TestFileManagerCancelDeletesPartFile(t *testing.T) {
	dir := t.TempDir()
	tr := newMockFileTransport()
	fm := NewFileManager(tr, dir)
	defer fm.Close()

	fm.HandleText(mustJSON(t, proto.FileMsg{
		Type: proto.FileUploadMeta,
		ID:   "up_cancel",
		Dir:  dir,
		Name: "partial.bin",
		Size: 1024,
	}))
	<-tr.textCh

	frame, _ := proto.EncodeFileChunk("up_cancel", []byte("partial-data"))
	fm.HandleBinary(frame)
	fm.HandleText(mustJSON(t, proto.FileMsg{Type: proto.FileCancel, ID: "up_cancel"}))

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("readdir: %v", err)
	}
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".plumedesk.part") {
			t.Fatalf("expected temp part file to be deleted, found %s", e.Name())
		}
	}
}

func TestFileManagerSecurityControls(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	tr := newMockFileTransport()
	fm := NewFileManagerWithOptions(tr, FileManagerOptions{
		AllowedRoot:    root,
		MaxUploadBytes: 1024,
	})
	defer fm.Close()

	// 1. Transfer ID path traversal rejected
	fm.HandleText(mustJSON(t, proto.FileMsg{
		Type: proto.FileUploadMeta,
		ID:   `../escape`,
		Dir:  root,
		Name: "a.txt",
		Size: 4,
	}))
	res := <-tr.textCh
	if res.OK {
		t.Fatalf("expected traversal transfer ID to be rejected")
	}

	// 2. UNC and device paths rejected
	for _, bad := range []string{`\\evil.example\share\secret.txt`, `\\.\PhysicalDrive0`, `\\?\C:\Windows\win.ini`} {
		fm.HandleText(mustJSON(t, proto.FileMsg{
			Type: proto.FileDownloadReq,
			ID:   "dl_bad",
			Path: bad,
		}))
		r := <-tr.textCh
		if r.OK {
			t.Fatalf("expected dangerous path %q to be rejected", bad)
		}
	}

	// 3. Reserved Windows names & NTFS ADS sanitized
	if got := sanitizeFilename("CON.txt"); !strings.HasPrefix(got, "_") {
		t.Fatalf("expected reserved name CON.txt sanitized, got %q", got)
	}
	if got := sanitizeFilename("NUL"); !strings.HasPrefix(got, "_") {
		t.Fatalf("expected reserved name NUL sanitized, got %q", got)
	}
	if got := sanitizeFilename("report.txt:zone.identifier"); got != "report.txt" {
		t.Fatalf("expected NTFS ADS stripped, got %q", got)
	}

	// 4. Sandbox root blocks outside access
	fm.HandleText(mustJSON(t, proto.FileMsg{
		Type: proto.FileListReq,
		ID:   "ls_out",
		Path: outside,
	}))
	lsResp := <-tr.textCh
	if lsResp.OK {
		t.Fatalf("expected sandbox to block outside path %q", outside)
	}

	// 5. Upload exceeding declared size is aborted and temp file removed
	fm.HandleText(mustJSON(t, proto.FileMsg{
		Type: proto.FileUploadMeta,
		ID:   "up_over",
		Dir:  root,
		Name: "over.bin",
		Size: 4,
	}))
	ack := <-tr.textCh
	if !ack.OK {
		t.Fatalf("expected ack for valid sandbox upload, got %+v", ack)
	}
	frame, _ := proto.EncodeFileChunk("up_over", []byte("12345678"))
	fm.HandleBinary(frame)
	overRes := <-tr.textCh
	if overRes.OK {
		t.Fatalf("expected oversize upload chunk to fail")
	}
	entries, _ := os.ReadDir(root)
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".plumedesk.part") {
			t.Fatalf("expected oversize part file removed, found %s", e.Name())
		}
	}

	// 6. Disabled mode rejects requests
	fmDis := NewFileManagerWithOptions(tr, FileManagerOptions{Disabled: true})
	defer fmDis.Close()
	fmDis.HandleText(mustJSON(t, proto.FileMsg{Type: proto.FileListReq, ID: "ls_dis"}))
	disResp := <-tr.textCh
	if disResp.OK {
		t.Fatalf("expected disabled FileManager to reject list_req")
	}
}

func TestFileManagerConcurrentBufferedUploads(t *testing.T) {
	dir := t.TempDir()
	tr := newMockFileTransport()
	fm := NewFileManager(tr, dir)
	defer fm.Close()

	const numTasks = 4
	const fileSize = 600 * 1024 // spans multiple 256KB buffer flushes
	type job struct {
		id      string
		payload []byte
		sha     string
	}
	jobs := make([]job, numTasks)
	for i := 0; i < numTasks; i++ {
		buf := make([]byte, fileSize)
		if _, err := rand.Read(buf); err != nil {
			t.Fatalf("rand: %v", err)
		}
		sum := sha256.Sum256(buf)
		id := string(rune('a'+i)) + "_conc"
		jobs[i] = job{id: id, payload: buf, sha: hex.EncodeToString(sum[:])}
		fm.HandleText(mustJSON(t, proto.FileMsg{
			Type: proto.FileUploadMeta,
			ID:   id,
			Dir:  dir,
			Name: id + ".bin",
			Size: int64(len(buf)),
		}))
	}

	acks := 0
	for acks < numTasks {
		msg := <-tr.textCh
		if msg.Type != proto.FileUploadAck || !msg.OK {
			t.Fatalf("expected upload ack, got %+v", msg)
		}
		acks++
	}

	var wg sync.WaitGroup
	for _, j := range jobs {
		wg.Add(1)
		go func(j job) {
			defer wg.Done()
			for off := 0; off < len(j.payload); off += proto.FileChunkPayloadSize {
				end := off + proto.FileChunkPayloadSize
				if end > len(j.payload) {
					end = len(j.payload)
				}
				frame, err := proto.EncodeFileChunk(j.id, j.payload[off:end])
				if err != nil {
					t.Errorf("encode chunk %s: %v", j.id, err)
					return
				}
				fm.HandleBinary(frame)
			}
			fm.HandleText(mustJSON(t, proto.FileMsg{
				Type:   proto.FileUploadDone,
				ID:     j.id,
				SHA256: j.sha,
			}))
		}(j)
	}
	wg.Wait()

	want := make(map[string]string, numTasks)
	for _, j := range jobs {
		want[j.id] = j.sha
	}
	deadline := time.After(5 * time.Second)
	for len(want) > 0 {
		select {
		case msg := <-tr.textCh:
			if msg.Type != proto.FileResult || !msg.OK {
				t.Fatalf("unexpected upload result: %+v", msg)
			}
			if exp, ok := want[msg.ID]; ok {
				if msg.SHA256 != exp {
					t.Fatalf("upload %s sha mismatch: got %s want %s", msg.ID, msg.SHA256, exp)
				}
				delete(want, msg.ID)
			}
		case <-deadline:
			t.Fatalf("timeout waiting for concurrent uploads, remaining=%d", len(want))
		}
	}
}

func TestFileManagerListTruncationAndSameNameConcurrency(t *testing.T) {
	dir := t.TempDir()
	tr := newMockFileTransport()
	fm := NewFileManager(tr, dir)
	defer fm.Close()

	// Create more than maxListEntries files to verify truncation.
	for i := 0; i < maxListEntries+25; i++ {
		name := filepath.Join(dir, "f_"+strings.Repeat("0", 4)+string(rune('a'+(i%26)))+"_"+time.Now().Format("")+intToStr(i)+".txt")
		if err := os.WriteFile(name, []byte("x"), 0o600); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}
	fm.HandleText(mustJSON(t, proto.FileMsg{
		Type: proto.FileListReq,
		ID:   "ls_big",
		Path: dir,
	}))
	select {
	case resp := <-tr.textCh:
		if !resp.OK {
			t.Fatalf("expected list ok, got err=%q", resp.Error)
		}
		if len(resp.Entries) > maxListEntries {
			t.Fatalf("expected <= %d entries, got %d", maxListEntries, len(resp.Entries))
		}
		if resp.Error == "" {
			t.Fatalf("expected truncation hint in Error field")
		}
		raw, _ := json.Marshal(resp)
		if len(raw) > maxListRespBytes {
			t.Fatalf("expected list response <= %d bytes, got %d", maxListRespBytes, len(raw))
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("timeout waiting for list_resp")
	}

	// Concurrent same-name uploads must produce distinct saved files.
	const sameName = "dup.txt"
	const numDup = 6
	for i := 0; i < numDup; i++ {
		id := "dup_" + intToStr(i)
		fm.HandleText(mustJSON(t, proto.FileMsg{
			Type: proto.FileUploadMeta,
			ID:   id,
			Dir:  dir,
			Name: sameName,
			Size: 3,
		}))
	}
	for i := 0; i < numDup; i++ {
		ack := <-tr.textCh
		if ack.Type != proto.FileUploadAck || !ack.OK {
			t.Fatalf("expected upload ack, got %+v", ack)
		}
	}
	var wg sync.WaitGroup
	for i := 0; i < numDup; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			id := "dup_" + intToStr(idx)
			frame, _ := proto.EncodeFileChunk(id, []byte("abc"))
			fm.HandleBinary(frame)
			fm.HandleText(mustJSON(t, proto.FileMsg{
				Type: proto.FileUploadDone,
				ID:   id,
			}))
		}(i)
	}
	wg.Wait()

	saved := make(map[string]bool, numDup)
	deadline := time.After(5 * time.Second)
	for len(saved) < numDup {
		select {
		case msg := <-tr.textCh:
			if msg.Type != proto.FileResult || !msg.OK {
				t.Fatalf("unexpected dup upload result: %+v", msg)
			}
			if saved[msg.SavedPath] {
				t.Fatalf("duplicate saved path %q overwritten", msg.SavedPath)
			}
			saved[msg.SavedPath] = true
		case <-deadline:
			t.Fatalf("timeout waiting for dup uploads, got %d/%d", len(saved), numDup)
		}
	}
}

func intToStr(n int) string {
	if n == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	return string(buf[i:])
}
