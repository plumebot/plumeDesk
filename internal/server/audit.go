package server

import (
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"sync"
	"time"
	"unicode/utf8"
)

const maxAuditDetailBytes = 256

// AuditEvent describes one structured security/connection audit record.
type AuditEvent struct {
	Time        string `json:"time"`
	Event       string `json:"event"`
	IP          string `json:"ip,omitempty"`
	Role        string `json:"role,omitempty"`
	DeviceID    string `json:"device_id,omitempty"`
	SessionID   string `json:"session_id,omitempty"`
	DurationSec int64  `json:"duration_sec,omitempty"`
	Detail      string `json:"detail,omitempty"`
}

// AuditLogger writes structured JSON lines to standard log and optionally an append-only file.
type AuditLogger struct {
	mu   sync.Mutex
	file *os.File
}

// NewAuditLogger creates an AuditLogger. Empty filePath logs to stderr only.
func NewAuditLogger(filePath string) (*AuditLogger, error) {
	if filePath == "" {
		return &AuditLogger{}, nil
	}
	if err := os.MkdirAll(filepath.Dir(filePath), 0755); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filePath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		return nil, err
	}
	return &AuditLogger{file: f}, nil
}

// Log records an audit event as compact JSON.
func (a *AuditLogger) Log(ev AuditEvent) {
	if a == nil {
		return
	}
	if ev.Time == "" {
		ev.Time = time.Now().Format(time.RFC3339)
	}
	if len(ev.Detail) > maxAuditDetailBytes {
		cut := maxAuditDetailBytes
		for cut > 0 && !utf8.RuneStart(ev.Detail[cut]) {
			cut--
		}
		ev.Detail = ev.Detail[:cut]
	}
	raw, err := json.Marshal(ev)
	if err != nil {
		return
	}
	line := string(raw)
	log.Printf("[audit] %s", line)

	a.mu.Lock()
	defer a.mu.Unlock()
	if a.file != nil {
		_, _ = a.file.Write(append(raw, '\n'))
	}
}

// Close closes the underlying audit log file if open.
func (a *AuditLogger) Close() error {
	if a == nil {
		return nil
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.file == nil {
		return nil
	}
	err := a.file.Close()
	a.file = nil
	return err
}
