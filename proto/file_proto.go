package proto

import "errors"

// FileChunkPayloadSize keeps framed binary chunks strictly below WebRTC's 16KB SCTP sweet spot.
const FileChunkPayloadSize = 16000

// File DataChannel JSON control message types.
const (
	FileListReq      = "list_req"
	FileListResp     = "list_resp"
	FileUploadMeta   = "upload_meta"
	FileUploadAck    = "upload_ack"
	FileUploadDone   = "upload_done"
	FileDownloadReq  = "download_req"
	FileDownloadMeta = "download_meta"
	FileDownloadDone = "download_done"
	FileCancel       = "cancel"
	FileResult       = "result"
)

// ErrInvalidFileChunk is returned when a binary file chunk frame is malformed.
var ErrInvalidFileChunk = errors.New("invalid file chunk frame")

// FileEntry describes a file or directory item returned by list_resp.
type FileEntry struct {
	Name    string `json:"name"`
	Path    string `json:"path"`
	IsDir   bool   `json:"is_dir"`
	Size    int64  `json:"size"`
	ModTime int64  `json:"mod_time"` // unix seconds
}

// FileShortcut describes a quick-jump folder or drive root.
type FileShortcut struct {
	Name string `json:"name"`
	Path string `json:"path"`
}

// FileMsg is the JSON envelope exchanged on the reliable "file" DataChannel.
type FileMsg struct {
	Type      string         `json:"type"`
	ID        string         `json:"id,omitempty"`
	Path      string         `json:"path,omitempty"`
	Parent    string         `json:"parent,omitempty"`
	Dir       string         `json:"dir,omitempty"`
	Name      string         `json:"name,omitempty"`
	Size      int64          `json:"size,omitempty"`
	SHA256    string         `json:"sha256,omitempty"`
	OK        bool           `json:"ok,omitempty"`
	SavedPath string         `json:"saved_path,omitempty"`
	Error     string         `json:"error,omitempty"`
	Entries   []FileEntry    `json:"entries,omitempty"`
	Shortcuts []FileShortcut `json:"shortcuts,omitempty"`
}

// EncodeFileChunkInto packs a binary chunk frame as [id_len:1B][id_utf8][payload]
// into dst, reusing dst's backing array when it has sufficient capacity to avoid allocations.
func EncodeFileChunkInto(dst []byte, id string, payload []byte) ([]byte, error) {
	if len(id) == 0 || len(id) > 255 {
		return nil, ErrInvalidFileChunk
	}
	need := 1 + len(id) + len(payload)
	if cap(dst) >= need {
		dst = dst[:need]
	} else {
		dst = make([]byte, need)
	}
	dst[0] = byte(len(id))
	copy(dst[1:], id)
	copy(dst[1+len(id):], payload)
	return dst, nil
}

// EncodeFileChunk packs a binary chunk frame as [id_len:1B][id_utf8][payload].
func EncodeFileChunk(id string, payload []byte) ([]byte, error) {
	return EncodeFileChunkInto(nil, id, payload)
}

// DecodeFileChunk unpacks a binary chunk frame created by EncodeFileChunk.
// Note: the returned payload slice shares backing memory with data.
func DecodeFileChunk(data []byte) (string, []byte, error) {
	if len(data) < 2 {
		return "", nil, ErrInvalidFileChunk
	}
	idLen := int(data[0])
	if idLen == 0 || 1+idLen > len(data) {
		return "", nil, ErrInvalidFileChunk
	}
	return string(data[1 : 1+idLen]), data[1+idLen:], nil
}
