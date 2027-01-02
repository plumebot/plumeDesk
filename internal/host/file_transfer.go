package host

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"

	"plumedesk/proto"
)

const (
	fileHighWaterMark      uint64 = 1024 * 1024 // 1 MB backpressure limit
	uploadWriteBufferSize  int    = 256 * 1024  // 256 KB buffered upload writer
	downloadReadBufferSize int    = 256 * 1024  // 256 KB buffered download reader
	defaultMaxUploadBytes  int64  = 4 << 30     // 4 GiB
	defaultMaxConcurrent   int    = 8
	maxTransferIDLen       int    = 64
	maxFilenameBytes       int    = 200
	maxListEntries         int    = 500
	maxListRespBytes       int    = 180 * 1024
	maxConcurrentLists     int    = 2
)

// FileManagerOptions configures security boundaries and limits for FileManager.
type FileManagerOptions struct {
	DefaultDir     string
	AllowedRoot    string
	Disabled       bool
	MaxUploadBytes int64
	MaxConcurrent  int
}

// FileTransport abstracts the WebRTC "file" DataChannel for testability.
type FileTransport interface {
	SendText(s string) error
	SendBinary(b []byte) error
	BufferedAmount() uint64
	WaitLowBuffer(cancel <-chan struct{}) bool
}

type uploadState struct {
	mu       sync.Mutex
	id       string
	dir      string
	name     string
	tempPath string
	file     *os.File
	bw       *bufio.Writer
	hasher   hash.Hash
	received int64
	expected int64
	closed   bool
}

func (up *uploadState) abortLocked() {
	if up.closed {
		return
	}
	up.closed = true
	_ = up.file.Close()
	_ = os.Remove(up.tempPath)
}

type downloadState struct {
	id     string
	cancel chan struct{}
}

// FileManager handles bidirectional chunked file transfers and host directory browsing.
type FileManager struct {
	tr             FileTransport
	defaultDir     string
	allowedRoot    string
	disabled       bool
	maxUploadBytes int64
	maxConcurrent  int

	mu        sync.Mutex
	renameMu  sync.Mutex
	listSem   chan struct{}
	closed    bool
	uploads   map[string]*uploadState
	downloads map[string]*downloadState
}

func NewFileManager(tr FileTransport, defaultDir string) *FileManager {
	return NewFileManagerWithOptions(tr, FileManagerOptions{DefaultDir: defaultDir})
}

func NewFileManagerWithOptions(tr FileTransport, opts FileManagerOptions) *FileManager {
	allowedRoot := strings.TrimSpace(opts.AllowedRoot)
	if allowedRoot != "" {
		if abs, err := filepath.Abs(filepath.Clean(allowedRoot)); err == nil {
			allowedRoot = abs
		}
	}
	defaultDir := strings.TrimSpace(opts.DefaultDir)
	if defaultDir == "" {
		if allowedRoot != "" {
			defaultDir = allowedRoot
		} else {
			defaultDir = detectDefaultUploadDir()
		}
	}
	maxUpload := opts.MaxUploadBytes
	if maxUpload <= 0 {
		maxUpload = defaultMaxUploadBytes
	}
	maxConc := opts.MaxConcurrent
	if maxConc <= 0 {
		maxConc = defaultMaxConcurrent
	}
	return &FileManager{
		tr:             tr,
		defaultDir:     defaultDir,
		allowedRoot:    allowedRoot,
		disabled:       opts.Disabled,
		maxUploadBytes: maxUpload,
		maxConcurrent:  maxConc,
		listSem:        make(chan struct{}, maxConcurrentLists),
		uploads:        make(map[string]*uploadState),
		downloads:      make(map[string]*downloadState),
	}
}

func isValidTransferID(id string) bool {
	if len(id) == 0 || len(id) > maxTransferIDLen {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		isAlpha := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
		isDigit := c >= '0' && c <= '9'
		if !isAlpha && !isDigit && c != '_' && c != '-' {
			return false
		}
	}
	return true
}

func isDangerousWindowsPath(p string) bool {
	if strings.HasPrefix(p, `\\`) || strings.HasPrefix(p, `//`) {
		return true
	}
	if strings.Contains(p, `\\.\`) || strings.Contains(p, `\\?\`) || strings.Contains(p, `//./`) || strings.Contains(p, `//?/`) {
		return true
	}
	vol := filepath.VolumeName(p)
	if strings.HasPrefix(vol, `\\`) || strings.HasPrefix(vol, `//`) {
		return true
	}
	return false
}

func resolveEvalSymlinksAllowMissing(path string) (string, error) {
	cur := path
	var tail []string
	for {
		resolved, err := filepath.EvalSymlinks(cur)
		if err == nil {
			for i := len(tail) - 1; i >= 0; i-- {
				resolved = filepath.Join(resolved, tail[i])
			}
			return resolved, nil
		}
		if !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return "", err
		}
		tail = append(tail, filepath.Base(cur))
		cur = parent
	}
}

func isPathWithinRoot(root, target string) bool {
	realRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			return false
		}
		realRoot = filepath.Clean(root)
	}
	realTarget, err := resolveEvalSymlinksAllowMissing(target)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			return false
		}
		realTarget = filepath.Clean(target)
	}
	rRoot := realRoot
	rTarget := realTarget
	if runtime.GOOS == "windows" {
		rRoot = strings.ToLower(rRoot)
		rTarget = strings.ToLower(rTarget)
	}
	rel, err := filepath.Rel(rRoot, rTarget)
	if err != nil {
		return false
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return false
	}
	return true
}

func resolveAndValidatePath(rawPath, defaultDir, allowedRoot string, allowMissingLeaf bool) (string, error) {
	target := strings.TrimSpace(rawPath)
	if target == "" {
		target = defaultDir
	}
	if isDangerousWindowsPath(target) {
		return "", fmt.Errorf("拒绝访问网络共享或系统设备路径")
	}
	cleaned := filepath.Clean(target)
	if isDangerousWindowsPath(cleaned) {
		return "", fmt.Errorf("拒绝访问网络共享或系统设备路径")
	}
	abs, err := filepath.Abs(cleaned)
	if err != nil {
		return "", err
	}
	if isDangerousWindowsPath(abs) {
		return "", fmt.Errorf("拒绝访问网络共享或系统设备路径")
	}
	if allowedRoot != "" {
		rootAbs, rerr := filepath.Abs(filepath.Clean(allowedRoot))
		if rerr != nil {
			return "", rerr
		}
		if allowMissingLeaf {
			if !isPathWithinRoot(rootAbs, abs) {
				return "", fmt.Errorf("拒绝访问沙箱目录之外的路径")
			}
		} else {
			if !isPathWithinRoot(rootAbs, abs) {
				return "", fmt.Errorf("拒绝访问沙箱目录之外的路径")
			}
		}
	}
	return abs, nil
}

func detectDefaultUploadDir() string {
	home, err := os.UserHomeDir()
	if err == nil && home != "" {
		for _, sub := range []string{"Desktop", "Downloads"} {
			p := filepath.Join(home, sub)
			if fi, serr := os.Stat(p); serr == nil && fi.IsDir() {
				return p
			}
		}
		return home
	}
	return os.TempDir()
}

func listShortcuts(defaultDir, allowedRoot string) []proto.FileShortcut {
	var out []proto.FileShortcut
	seen := make(map[string]bool)
	add := func(name, p string) {
		if p == "" {
			return
		}
		clean := filepath.Clean(p)
		if allowedRoot != "" && !isPathWithinRoot(allowedRoot, clean) {
			return
		}
		if fi, err := os.Stat(clean); err == nil && fi.IsDir() && !seen[clean] {
			seen[clean] = true
			out = append(out, proto.FileShortcut{Name: name, Path: clean})
		}
	}

	if allowedRoot != "" {
		add("沙箱根目录", allowedRoot)
		if defaultDir != "" && defaultDir != allowedRoot {
			add("默认", defaultDir)
		}
		return out
	}

	if home, err := os.UserHomeDir(); err == nil && home != "" {
		add("桌面", filepath.Join(home, "Desktop"))
		add("下载", filepath.Join(home, "Downloads"))
		add("文档", filepath.Join(home, "Documents"))
		add("主目录", home)
	}
	add("默认", defaultDir)

	if runtime.GOOS == "windows" {
		for _, root := range listPlatformDrives() {
			if !seen[root] {
				seen[root] = true
				out = append(out, proto.FileShortcut{Name: strings.TrimSuffix(root, "\\"), Path: root})
			}
		}
	} else {
		add("/", "/")
	}
	return out
}

func (m *FileManager) sendJSON(msg proto.FileMsg) {
	if m.tr == nil {
		return
	}
	raw, err := json.Marshal(msg)
	if err != nil {
		return
	}
	if err := m.tr.SendText(string(raw)); err != nil {
		log.Printf("[file] sendJSON(%s, id=%s) failed: %v", msg.Type, msg.ID, err)
	}
}

// HandleText processes a JSON control message from the "file" DataChannel.
func (m *FileManager) HandleText(data []byte) {
	var msg proto.FileMsg
	if err := json.Unmarshal(data, &msg); err != nil {
		return
	}
	switch msg.Type {
	case proto.FileListReq:
		m.dispatchList(msg)
	case proto.FileUploadMeta:
		m.handleUploadMeta(msg)
	case proto.FileUploadDone:
		m.handleUploadDone(msg)
	case proto.FileDownloadReq:
		m.handleDownloadReq(msg)
	case proto.FileCancel:
		m.handleCancel(msg.ID)
	}
}

func (m *FileManager) dispatchList(msg proto.FileMsg) {
	m.mu.Lock()
	closed := m.closed
	m.mu.Unlock()
	if closed {
		return
	}
	select {
	case m.listSem <- struct{}{}:
		go func() {
			defer func() { <-m.listSem }()
			m.handleList(msg)
		}()
	default:
		m.sendJSON(proto.FileMsg{
			Type:  proto.FileListResp,
			ID:    msg.ID,
			OK:    false,
			Error: "目录浏览请求过于频繁，请稍后重试",
		})
	}
}

// HandleBinary processes a framed binary chunk from the "file" DataChannel.
func (m *FileManager) HandleBinary(data []byte) {
	if m.disabled {
		return
	}
	id, payload, err := proto.DecodeFileChunk(data)
	if err != nil || !isValidTransferID(id) {
		return
	}
	m.mu.Lock()
	up, ok := m.uploads[id]
	m.mu.Unlock()
	if !ok {
		return
	}

	var errMsg string
	up.mu.Lock()
	if up.closed {
		up.mu.Unlock()
		return
	}
	nextSize := up.received + int64(len(payload))
	if (up.expected >= 0 && nextSize > up.expected) || nextSize > m.maxUploadBytes {
		up.abortLocked()
		errMsg = "上传数据超出声明大小或系统限制"
	} else {
		n, werr := up.bw.Write(payload)
		if werr == nil {
			up.received += int64(n)
			_, _ = up.hasher.Write(payload)
		} else {
			up.abortLocked()
			errMsg = werr.Error()
		}
	}
	up.mu.Unlock()

	if errMsg != "" {
		m.mu.Lock()
		if cur, exists := m.uploads[id]; exists && cur == up {
			delete(m.uploads, id)
		}
		m.mu.Unlock()
		m.sendJSON(proto.FileMsg{Type: proto.FileResult, ID: id, OK: false, Error: errMsg})
	}
}

func (m *FileManager) handleList(msg proto.FileMsg) {
	if m.disabled {
		m.sendJSON(proto.FileMsg{
			Type:  proto.FileListResp,
			ID:    msg.ID,
			OK:    false,
			Error: "被控端已禁用文件传输",
		})
		return
	}
	target, err := resolveAndValidatePath(msg.Path, m.defaultDir, m.allowedRoot, false)
	if err != nil {
		m.sendJSON(proto.FileMsg{
			Type:      proto.FileListResp,
			ID:        msg.ID,
			OK:        false,
			Error:     err.Error(),
			Shortcuts: listShortcuts(m.defaultDir, m.allowedRoot),
		})
		return
	}

	entries, err := os.ReadDir(target)
	if err != nil {
		m.sendJSON(proto.FileMsg{
			Type:      proto.FileListResp,
			ID:        msg.ID,
			Path:      target,
			OK:        false,
			Error:     err.Error(),
			Shortcuts: listShortcuts(m.defaultDir, m.allowedRoot),
		})
		return
	}

	items := make([]proto.FileEntry, 0, len(entries))
	for _, e := range entries {
		info, ierr := e.Info()
		if ierr != nil {
			continue
		}
		items = append(items, proto.FileEntry{
			Name:    e.Name(),
			Path:    filepath.Join(target, e.Name()),
			IsDir:   e.IsDir(),
			Size:    info.Size(),
			ModTime: info.ModTime().Unix(),
		})
	}
	sort.Slice(items, func(i, j int) bool {
		if items[i].IsDir != items[j].IsDir {
			return items[i].IsDir
		}
		return strings.ToLower(items[i].Name) < strings.ToLower(items[j].Name)
	})

	parent := filepath.Dir(target)
	if parent == target || (m.allowedRoot != "" && !isPathWithinRoot(m.allowedRoot, parent)) {
		parent = ""
	}
	totalItems := len(items)
	truncated := false
	if len(items) > maxListEntries {
		items = items[:maxListEntries]
		truncated = true
	}
	resp := proto.FileMsg{
		Type:      proto.FileListResp,
		ID:        msg.ID,
		Path:      target,
		Parent:    parent,
		OK:        true,
		Entries:   items,
		Shortcuts: listShortcuts(m.defaultDir, m.allowedRoot),
	}
	for len(resp.Entries) > 0 {
		raw, merr := json.Marshal(resp)
		if merr != nil {
			break
		}
		if len(raw) <= maxListRespBytes {
			break
		}
		truncated = true
		nextLen := len(resp.Entries) / 2
		if nextLen == len(resp.Entries) {
			nextLen--
		}
		resp.Entries = resp.Entries[:nextLen]
	}
	if truncated {
		resp.Error = fmt.Sprintf("目录条目过多，已截断显示前 %d/%d 项", len(resp.Entries), totalItems)
	}
	m.sendJSON(resp)
}

var windowsReservedNames = map[string]bool{
	"CON": true, "PRN": true, "AUX": true, "NUL": true,
	"COM1": true, "COM2": true, "COM3": true, "COM4": true, "COM5": true,
	"COM6": true, "COM7": true, "COM8": true, "COM9": true,
	"COM\u00b9": true, "COM\u00b2": true, "COM\u00b3": true,
	"LPT1": true, "LPT2": true, "LPT3": true, "LPT4": true, "LPT5": true,
	"LPT6": true, "LPT7": true, "LPT8": true, "LPT9": true,
	"LPT\u00b9": true, "LPT\u00b2": true, "LPT\u00b3": true,
}

func sanitizeFilename(name string) string {
	name = strings.TrimSpace(name)
	// Strip path separators first (handles both POSIX and Windows separators).
	if idx := strings.LastIndexAny(name, `/\`); idx >= 0 {
		name = name[idx+1:]
	}
	// Strip NTFS ADS suffix (e.g. "file.txt:zone.identifier") and drive prefixes ("C:evil").
	if idx := strings.IndexByte(name, ':'); idx >= 0 {
		before := name[:idx]
		after := name[idx+1:]
		if len(before) <= 1 && after != "" {
			name = after
		} else {
			name = before
		}
	}

	var b strings.Builder
	for _, r := range name {
		if r < 0x20 || r == 0x7f || strings.ContainsRune(`<>:"/\|?*`, r) {
			b.WriteByte('_')
		} else {
			b.WriteRune(r)
		}
	}
	name = strings.TrimSpace(b.String())
	name = strings.TrimRight(name, ". ")
	name = filepath.Base(name)
	name = strings.TrimRight(strings.TrimSpace(name), ". ")
	if name == "" || name == "." || name == ".." {
		return "unnamed_file"
	}

	baseUpper := strings.ToUpper(name)
	if dot := strings.IndexByte(baseUpper, '.'); dot >= 0 {
		baseUpper = baseUpper[:dot]
	}
	if windowsReservedNames[baseUpper] {
		name = "_" + name
	}

	if len(name) > maxFilenameBytes {
		ext := filepath.Ext(name)
		if len(ext) > 32 {
			ext = ""
		}
		stem := strings.TrimSuffix(name, ext)
		limit := maxFilenameBytes - len(ext)
		var tb strings.Builder
		for _, r := range stem {
			if tb.Len()+len(string(r)) > limit {
				break
			}
			tb.WriteRune(r)
		}
		name = strings.TrimRight(tb.String(), ". ") + ext
		if name == "" || name == "." || name == ".." {
			return "unnamed_file"
		}
	}
	return name
}

func uniqueDestPath(dir, name string) string {
	candidate := filepath.Join(dir, name)
	if _, err := os.Stat(candidate); os.IsNotExist(err) {
		return candidate
	}
	ext := filepath.Ext(name)
	base := strings.TrimSuffix(name, ext)
	for i := 1; i < 10000; i++ {
		next := filepath.Join(dir, fmt.Sprintf("%s (%d)%s", base, i, ext))
		if _, err := os.Stat(next); os.IsNotExist(err) {
			return next
		}
	}
	return filepath.Join(dir, fmt.Sprintf("%s_%d%s", base, os.Getpid(), ext))
}

func (m *FileManager) handleUploadMeta(msg proto.FileMsg) {
	if m.disabled {
		m.sendJSON(proto.FileMsg{Type: proto.FileResult, ID: msg.ID, OK: false, Error: "被控端已禁用文件传输"})
		return
	}
	if !isValidTransferID(msg.ID) {
		m.sendJSON(proto.FileMsg{Type: proto.FileResult, ID: msg.ID, OK: false, Error: "无效的传输 ID"})
		return
	}
	if msg.Size < 0 || msg.Size > m.maxUploadBytes {
		m.sendJSON(proto.FileMsg{Type: proto.FileResult, ID: msg.ID, OK: false, Error: "文件大小超出限制"})
		return
	}
	dir, err := resolveAndValidatePath(msg.Dir, m.defaultDir, m.allowedRoot, true)
	if err != nil {
		m.sendJSON(proto.FileMsg{Type: proto.FileResult, ID: msg.ID, OK: false, Error: err.Error()})
		return
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		m.sendJSON(proto.FileMsg{Type: proto.FileResult, ID: msg.ID, OK: false, Error: err.Error()})
		return
	}
	name := sanitizeFilename(msg.Name)
	tempPath := filepath.Join(dir, fmt.Sprintf(".%s.%s.plumedesk.part", name, msg.ID))

	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return
	}
	prev := m.uploads[msg.ID]
	if prev != nil {
		delete(m.uploads, msg.ID)
	}
	if len(m.uploads) >= m.maxConcurrent {
		m.mu.Unlock()
		if prev != nil {
			prev.mu.Lock()
			prev.abortLocked()
			prev.mu.Unlock()
		}
		m.sendJSON(proto.FileMsg{Type: proto.FileResult, ID: msg.ID, OK: false, Error: "并发上传任务已达上限"})
		return
	}
	m.mu.Unlock()

	if prev != nil {
		prev.mu.Lock()
		prev.abortLocked()
		prev.mu.Unlock()
	}

	f, err := os.OpenFile(tempPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		m.sendJSON(proto.FileMsg{Type: proto.FileResult, ID: msg.ID, OK: false, Error: err.Error()})
		return
	}

	newUp := &uploadState{
		id:       msg.ID,
		dir:      dir,
		name:     name,
		tempPath: tempPath,
		file:     f,
		bw:       bufio.NewWriterSize(f, uploadWriteBufferSize),
		hasher:   sha256.New(),
		expected: msg.Size,
	}

	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		_ = f.Close()
		_ = os.Remove(tempPath)
		return
	}
	var racePrev *uploadState
	if p, ok := m.uploads[msg.ID]; ok {
		racePrev = p
		delete(m.uploads, msg.ID)
	} else if len(m.uploads) >= m.maxConcurrent {
		m.mu.Unlock()
		_ = f.Close()
		_ = os.Remove(tempPath)
		m.sendJSON(proto.FileMsg{Type: proto.FileResult, ID: msg.ID, OK: false, Error: "并发上传任务已达上限"})
		return
	}
	m.uploads[msg.ID] = newUp
	m.mu.Unlock()

	if racePrev != nil {
		racePrev.mu.Lock()
		if !racePrev.closed {
			racePrev.closed = true
			_ = racePrev.file.Close()
			if racePrev.tempPath != tempPath {
				_ = os.Remove(racePrev.tempPath)
			}
		}
		racePrev.mu.Unlock()
	}

	m.sendJSON(proto.FileMsg{Type: proto.FileUploadAck, ID: msg.ID, OK: true})
}

func (m *FileManager) handleUploadDone(msg proto.FileMsg) {
	if m.disabled || !isValidTransferID(msg.ID) {
		m.sendJSON(proto.FileMsg{Type: proto.FileResult, ID: msg.ID, OK: false, Error: "无效的上传完成请求"})
		return
	}
	m.mu.Lock()
	up, ok := m.uploads[msg.ID]
	if ok {
		delete(m.uploads, msg.ID)
	}
	m.mu.Unlock()
	if !ok {
		m.sendJSON(proto.FileMsg{Type: proto.FileResult, ID: msg.ID, OK: false, Error: "upload session not found"})
		return
	}

	up.mu.Lock()
	if up.closed {
		up.mu.Unlock()
		m.sendJSON(proto.FileMsg{Type: proto.FileResult, ID: msg.ID, OK: false, Error: "upload session already closed"})
		return
	}
	up.closed = true
	flushErr := up.bw.Flush()
	closeErr := up.file.Close()
	received := up.received
	expected := up.expected
	tempPath := up.tempPath
	dir := up.dir
	name := up.name
	sum := hex.EncodeToString(up.hasher.Sum(nil))
	up.mu.Unlock()

	if flushErr != nil {
		_ = os.Remove(tempPath)
		m.sendJSON(proto.FileMsg{
			Type:  proto.FileResult,
			ID:    msg.ID,
			OK:    false,
			Error: "刷新上传缓冲失败: " + flushErr.Error(),
		})
		return
	}
	if closeErr != nil {
		_ = os.Remove(tempPath)
		m.sendJSON(proto.FileMsg{
			Type:  proto.FileResult,
			ID:    msg.ID,
			OK:    false,
			Error: "关闭上传临时文件失败: " + closeErr.Error(),
		})
		return
	}
	if expected >= 0 && received != expected {
		_ = os.Remove(tempPath)
		m.sendJSON(proto.FileMsg{
			Type:  proto.FileResult,
			ID:    msg.ID,
			OK:    false,
			Error: "上传字节数与声明大小不一致",
		})
		return
	}
	if msg.SHA256 != "" && !strings.EqualFold(msg.SHA256, sum) {
		_ = os.Remove(tempPath)
		m.sendJSON(proto.FileMsg{
			Type:  proto.FileResult,
			ID:    msg.ID,
			OK:    false,
			Error: "SHA-256 校验不一致",
		})
		return
	}

	m.renameMu.Lock()
	dest := uniqueDestPath(dir, name)
	err := os.Rename(tempPath, dest)
	m.renameMu.Unlock()
	if err != nil {
		_ = os.Remove(tempPath)
		m.sendJSON(proto.FileMsg{Type: proto.FileResult, ID: msg.ID, OK: false, Error: err.Error()})
		return
	}
	log.Printf("[file] uploaded %s (%d bytes, sha256=%s)", dest, received, sum[:12])
	m.sendJSON(proto.FileMsg{
		Type:      proto.FileResult,
		ID:        msg.ID,
		OK:        true,
		SavedPath: dest,
		Size:      received,
		SHA256:    sum,
	})
}

func (m *FileManager) handleDownloadReq(msg proto.FileMsg) {
	if m.disabled {
		m.sendJSON(proto.FileMsg{Type: proto.FileResult, ID: msg.ID, OK: false, Error: "被控端已禁用文件传输"})
		return
	}
	if !isValidTransferID(msg.ID) || strings.TrimSpace(msg.Path) == "" {
		m.sendJSON(proto.FileMsg{Type: proto.FileResult, ID: msg.ID, OK: false, Error: "invalid download request"})
		return
	}
	target, err := resolveAndValidatePath(msg.Path, m.defaultDir, m.allowedRoot, false)
	if err != nil {
		m.sendJSON(proto.FileMsg{Type: proto.FileResult, ID: msg.ID, OK: false, Error: err.Error()})
		return
	}
	fi, err := os.Stat(target)
	if err != nil {
		m.sendJSON(proto.FileMsg{Type: proto.FileResult, ID: msg.ID, OK: false, Error: err.Error()})
		return
	}
	if fi.IsDir() {
		m.sendJSON(proto.FileMsg{Type: proto.FileResult, ID: msg.ID, OK: false, Error: "暂不支持直接下载文件夹"})
		return
	}
	if !fi.Mode().IsRegular() {
		m.sendJSON(proto.FileMsg{Type: proto.FileResult, ID: msg.ID, OK: false, Error: "仅允许下载常规文件"})
		return
	}

	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return
	}
	if _, exists := m.downloads[msg.ID]; !exists && len(m.downloads) >= m.maxConcurrent {
		m.mu.Unlock()
		m.sendJSON(proto.FileMsg{Type: proto.FileResult, ID: msg.ID, OK: false, Error: "并发下载任务已达上限"})
		return
	}
	m.mu.Unlock()

	f, err := os.Open(target)
	if err != nil {
		m.sendJSON(proto.FileMsg{Type: proto.FileResult, ID: msg.ID, OK: false, Error: err.Error()})
		return
	}

	dl := &downloadState{id: msg.ID, cancel: make(chan struct{})}
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		_ = f.Close()
		return
	}
	if prev, ok := m.downloads[msg.ID]; ok {
		close(prev.cancel)
		delete(m.downloads, msg.ID)
	} else if len(m.downloads) >= m.maxConcurrent {
		m.mu.Unlock()
		_ = f.Close()
		m.sendJSON(proto.FileMsg{Type: proto.FileResult, ID: msg.ID, OK: false, Error: "并发下载任务已达上限"})
		return
	}
	m.downloads[msg.ID] = dl
	m.mu.Unlock()

	m.sendJSON(proto.FileMsg{
		Type: proto.FileDownloadMeta,
		ID:   msg.ID,
		Name: fi.Name(),
		Path: target,
		Size: fi.Size(),
		OK:   true,
	})

	go m.streamDownload(dl, f, fi.Name(), fi.Size())
}

func (m *FileManager) streamDownload(dl *downloadState, f *os.File, name string, size int64) {
	defer func() {
		_ = f.Close()
		m.mu.Lock()
		if cur, ok := m.downloads[dl.id]; ok && cur == dl {
			delete(m.downloads, dl.id)
		}
		m.mu.Unlock()
	}()

	hasher := sha256.New()
	br := bufio.NewReaderSize(f, downloadReadBufferSize)
	headerLen := 1 + len(dl.id)
	frameBuf := make([]byte, headerLen+proto.FileChunkPayloadSize)
	frameBuf[0] = byte(len(dl.id))
	copy(frameBuf[1:], dl.id)
	payloadBuf := frameBuf[headerLen:]
	var sent int64

	for {
		select {
		case <-dl.cancel:
			m.sendJSON(proto.FileMsg{Type: proto.FileResult, ID: dl.id, OK: false, Error: "已取消"})
			return
		default:
		}

		for m.tr.BufferedAmount() > fileHighWaterMark {
			if !m.tr.WaitLowBuffer(dl.cancel) {
				m.sendJSON(proto.FileMsg{Type: proto.FileResult, ID: dl.id, OK: false, Error: "已取消"})
				return
			}
		}

		n, rerr := br.Read(payloadBuf)
		if n > 0 {
			_, _ = hasher.Write(payloadBuf[:n])
			if serr := m.tr.SendBinary(frameBuf[:headerLen+n]); serr != nil {
				return
			}
			sent += int64(n)
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			m.sendJSON(proto.FileMsg{Type: proto.FileResult, ID: dl.id, OK: false, Error: rerr.Error()})
			return
		}
	}

	sum := hex.EncodeToString(hasher.Sum(nil))
	log.Printf("[file] sent %s (%d/%d bytes, sha256=%s)", name, sent, size, sum[:12])
	m.sendJSON(proto.FileMsg{
		Type:   proto.FileDownloadDone,
		ID:     dl.id,
		Name:   name,
		Size:   sent,
		SHA256: sum,
		OK:     true,
	})
}

func (m *FileManager) handleCancel(id string) {
	if !isValidTransferID(id) {
		return
	}
	m.mu.Lock()
	up := m.uploads[id]
	if up != nil {
		delete(m.uploads, id)
	}
	dl := m.downloads[id]
	if dl != nil {
		delete(m.downloads, id)
	}
	m.mu.Unlock()

	if up != nil {
		up.mu.Lock()
		up.abortLocked()
		up.mu.Unlock()
	}
	if dl != nil {
		close(dl.cancel)
	}
}

// Close aborts all active transfers and cleans up temporary .part files.
func (m *FileManager) Close() {
	m.mu.Lock()
	m.closed = true
	ups := m.uploads
	m.uploads = make(map[string]*uploadState)
	dls := m.downloads
	m.downloads = make(map[string]*downloadState)
	m.mu.Unlock()

	for _, up := range ups {
		up.mu.Lock()
		up.abortLocked()
		up.mu.Unlock()
	}
	for _, dl := range dls {
		close(dl.cancel)
	}
}
