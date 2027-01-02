//go:build windows

package host

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	cryptProtectLocalMachine = 0x00000004
	cryptProtectUIForbidden  = 0x00000001
	unlockCooldown           = 3 * time.Second
)

var (
	modCrypt32              = windows.NewLazySystemDLL("crypt32.dll")
	procCryptProtectData    = modCrypt32.NewProc("CryptProtectData")
	procCryptUnprotectData  = modCrypt32.NewProc("CryptUnprotectData")
	unlockDPAPIEntropyBytes = []byte("PlumeDesk.AutoUnlock.v1")
)

type dataBlob struct {
	cbData uint32
	pbData *byte
}

func zeroBytes(b []byte) {
	for i := range b {
		b[i] = 0
	}
}

func dpapiProtect(plain []byte) ([]byte, error) {
	if len(plain) == 0 {
		return nil, errors.New("empty secret")
	}
	in := dataBlob{cbData: uint32(len(plain)), pbData: &plain[0]}
	ent := dataBlob{cbData: uint32(len(unlockDPAPIEntropyBytes)), pbData: &unlockDPAPIEntropyBytes[0]}
	var out dataBlob
	ok, _, err := procCryptProtectData.Call(
		uintptr(unsafe.Pointer(&in)),
		0,
		uintptr(unsafe.Pointer(&ent)),
		0,
		0,
		cryptProtectLocalMachine|cryptProtectUIForbidden,
		uintptr(unsafe.Pointer(&out)),
	)
	if ok == 0 {
		return nil, fmt.Errorf("CryptProtectData: %w", err)
	}
	defer windows.LocalFree(windows.Handle(unsafe.Pointer(out.pbData)))
	res := make([]byte, out.cbData)
	copy(res, unsafe.Slice(out.pbData, out.cbData))
	return res, nil
}

func dpapiUnprotect(cipher []byte) ([]byte, error) {
	if len(cipher) == 0 {
		return nil, errors.New("empty cipher")
	}
	in := dataBlob{cbData: uint32(len(cipher)), pbData: &cipher[0]}
	ent := dataBlob{cbData: uint32(len(unlockDPAPIEntropyBytes)), pbData: &unlockDPAPIEntropyBytes[0]}
	var out dataBlob
	ok, _, err := procCryptUnprotectData.Call(
		uintptr(unsafe.Pointer(&in)),
		0,
		uintptr(unsafe.Pointer(&ent)),
		0,
		0,
		cryptProtectUIForbidden,
		uintptr(unsafe.Pointer(&out)),
	)
	if ok == 0 {
		return nil, fmt.Errorf("CryptUnprotectData: %w", err)
	}
	defer func() {
		if out.pbData != nil {
			zeroBytes(unsafe.Slice(out.pbData, out.cbData))
			_, _ = windows.LocalFree(windows.Handle(unsafe.Pointer(out.pbData)))
		}
	}()
	res := make([]byte, out.cbData)
	copy(res, unsafe.Slice(out.pbData, out.cbData))
	return res, nil
}

type unlockStoreFile struct {
	AutoUnlock bool   `json:"auto_unlock"`
	SecretEnc  []byte `json:"secret_enc,omitempty"`
}

// UnlockManager stores an optional Windows unlock PIN/password encrypted locally with DPAPI.
// Credentials are never returned to clients, never sent through the signaling server,
// never copied to the clipboard, and never logged.
type UnlockManager struct {
	mu          sync.Mutex
	filePath    string
	autoUnlock  bool
	configured  bool
	lastAttempt time.Time
}

func defaultUnlockStorePath() string {
	if pd := strings.TrimSpace(os.Getenv("ProgramData")); pd != "" {
		dir := filepath.Join(pd, "PlumeDesk")
		if os.MkdirAll(dir, 0700) == nil {
			testFile := filepath.Join(dir, ".write_test")
			if f, err := os.OpenFile(testFile, os.O_CREATE|os.O_WRONLY, 0600); err == nil {
				_ = f.Close()
				_ = os.Remove(testFile)
				return filepath.Join(dir, "unlock.dpapi")
			}
		}
	}
	if la := strings.TrimSpace(os.Getenv("LOCALAPPDATA")); la != "" {
		return filepath.Join(la, "PlumeDesk", "unlock.dpapi")
	}
	return filepath.Join(os.TempDir(), "PlumeDesk", "unlock.dpapi")
}

// NewUnlockManager creates a manager backed by the default local DPAPI store.
func NewUnlockManager() *UnlockManager {
	return NewUnlockManagerAt(defaultUnlockStorePath())
}

// NewUnlockManagerAt creates a manager backed by a specific file path (useful for tests).
func NewUnlockManagerAt(path string) *UnlockManager {
	m := &UnlockManager{filePath: path}
	m.reloadLocked()
	return m
}

func (m *UnlockManager) readStoreLocked() unlockStoreFile {
	raw, err := os.ReadFile(m.filePath)
	if err != nil {
		return unlockStoreFile{}
	}
	var st unlockStoreFile
	if err := json.Unmarshal(raw, &st); err != nil {
		return unlockStoreFile{}
	}
	return st
}

func (m *UnlockManager) reloadLocked() {
	st := m.readStoreLocked()
	m.autoUnlock = st.AutoUnlock
	m.configured = len(st.SecretEnc) > 0
}

func (m *UnlockManager) writeStoreLocked(st unlockStoreFile) error {
	if err := os.MkdirAll(filepath.Dir(m.filePath), 0700); err != nil {
		return err
	}
	raw, err := json.Marshal(st)
	if err != nil {
		return err
	}
	if err := os.WriteFile(m.filePath, raw, 0600); err != nil {
		return err
	}
	m.autoUnlock = st.AutoUnlock
	m.configured = len(st.SecretEnc) > 0
	return nil
}

// Configured reports whether a local DPAPI-encrypted unlock credential is saved.
func (m *UnlockManager) Configured() bool {
	if m == nil {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.reloadLocked()
	return m.configured
}

// AutoUnlockEnabled reports whether automatic unlock is enabled when connecting to a locked screen.
func (m *UnlockManager) AutoUnlockEnabled() bool {
	if m == nil {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.reloadLocked()
	return m.autoUnlock
}

// Save updates the locally encrypted secret (when non-empty) and/or the auto-unlock toggle.
func (m *UnlockManager) Save(secret string, autoUnlock *bool) error {
	if m == nil {
		return errors.New("unlock manager unavailable")
	}
	m.mu.Lock()
	defer m.mu.Unlock()

	st := m.readStoreLocked()
	if secret != "" {
		buf := []byte(secret)
		enc, err := dpapiProtect(buf)
		zeroBytes(buf)
		if err != nil {
			return err
		}
		st.SecretEnc = enc
	}
	if autoUnlock != nil {
		st.AutoUnlock = *autoUnlock
	}
	return m.writeStoreLocked(st)
}

// Clear overwrites and removes the locally stored unlock credential.
func (m *UnlockManager) Clear() error {
	if m == nil {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()

	if fi, err := os.Stat(m.filePath); err == nil && fi.Size() > 0 {
		zeros := make([]byte, fi.Size())
		_ = os.WriteFile(m.filePath, zeros, 0600)
	}
	if err := os.Remove(m.filePath); err != nil && !os.IsNotExist(err) {
		return err
	}
	m.autoUnlock = false
	m.configured = false
	return nil
}

func (m *UnlockManager) loadSecretBytesLocked() ([]byte, error) {
	st := m.readStoreLocked()
	if len(st.SecretEnc) == 0 {
		return nil, errors.New("未保存解锁密码")
	}
	return dpapiUnprotect(st.SecretEnc)
}

// UnlockNow attempts to unlock the local Windows lock screen using either overrideSecret
// or the locally stored DPAPI credential. Cleans decrypted bytes immediately after typing.
func (m *UnlockManager) UnlockNow(injector *InputInjector, overrideSecret string) (bool, string) {
	if m == nil || injector == nil {
		return false, "解锁模块未就绪"
	}
	if !IsSessionLocked() {
		return true, "当前桌面未锁屏"
	}
	if !CanAccessSecureDesktop() {
		return false, "请先在被控端开启「无人值守服务」以支持锁屏操控与自动解锁"
	}

	m.mu.Lock()
	if !m.lastAttempt.IsZero() && time.Since(m.lastAttempt) < unlockCooldown {
		m.mu.Unlock()
		return false, "操作过于频繁，请 3 秒后重试"
	}
	m.lastAttempt = time.Now()

	var secretBytes []byte
	var err error
	if overrideSecret != "" {
		secretBytes = []byte(overrideSecret)
	} else {
		secretBytes, err = m.loadSecretBytesLocked()
	}
	m.mu.Unlock()

	if err != nil {
		return false, "未配置自动解锁密码，请先输入密码解锁"
	}
	defer zeroBytes(secretBytes)

	// Wait briefly for the Winlogon secure desktop to become active after lock triggers.
	initialDesk, _ := GetInputDesktopName()
	sawNonWinlogon := !strings.EqualFold(initialDesk, "Winlogon")
	winlogonDeadline := time.Now().Add(2500 * time.Millisecond)
	curDesk := initialDesk
	for !strings.EqualFold(curDesk, "Winlogon") && time.Now().Before(winlogonDeadline) {
		if !IsSessionLocked() {
			return true, "已成功解锁桌面"
		}
		time.Sleep(100 * time.Millisecond)
		curDesk, _ = GetInputDesktopName()
	}
	if sawNonWinlogon && strings.EqualFold(curDesk, "Winlogon") {
		time.Sleep(500 * time.Millisecond)
	}

	if serr := injector.SyncDesktopNow(); serr != nil {
		log.Printf("[unlock] SyncDesktopNow warning before unlock: %v", serr)
	}
	injector.ReleaseAllKeys()

	// Wake display and dismiss Windows lock screen curtain.
	injector.WakeDisplay()
	injector.MoveRel(2, 0)
	injector.MoveRel(-2, 0)
	time.Sleep(150 * time.Millisecond)

	if IsCADRequired() {
		if err := SendSAS(); err != nil {
			log.Printf("[unlock] SendSAS warning: %v", err)
		}
		time.Sleep(750 * time.Millisecond)
	} else {
		injector.Key("Space", true)
		time.Sleep(45 * time.Millisecond)
		injector.Key("Space", false)
		time.Sleep(850 * time.Millisecond)
	}

	if !IsSessionLocked() {
		_ = injector.SyncDesktopNow()
		log.Printf("[unlock] desktop unlocked")
		return true, "已成功解锁桌面"
	}

	// Clear any pre-existing characters or space captured by the password box.
	injector.Key("ControlLeft", true)
	time.Sleep(20 * time.Millisecond)
	injector.Key("KeyA", true)
	time.Sleep(25 * time.Millisecond)
	injector.Key("KeyA", false)
	time.Sleep(20 * time.Millisecond)
	injector.Key("ControlLeft", false)
	time.Sleep(40 * time.Millisecond)
	for n := 0; n < 2; n++ {
		injector.Key("Backspace", true)
		time.Sleep(25 * time.Millisecond)
		injector.Key("Backspace", false)
		time.Sleep(35 * time.Millisecond)
	}
	time.Sleep(80 * time.Millisecond)

	if !IsSessionLocked() {
		_ = injector.SyncDesktopNow()
		log.Printf("[unlock] desktop unlocked")
		return true, "已成功解锁桌面"
	}

	// Inject secret via paced real VK+ScanCode keystrokes (never via clipboard, never logged).
	injector.TypeSecretBytes(secretBytes, func() bool { return !IsSessionLocked() })
	zeroBytes(secretBytes)

	// Allow Windows Hello PIN auto-submit before sending Enter.
	time.Sleep(350 * time.Millisecond)
	if IsSessionLocked() {
		injector.Key("Enter", true)
		time.Sleep(45 * time.Millisecond)
		injector.Key("Enter", false)
	}

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if !IsSessionLocked() {
			_ = injector.SyncDesktopNow()
			log.Printf("[unlock] desktop unlocked")
			return true, "已成功解锁桌面"
		}
		time.Sleep(200 * time.Millisecond)
	}
	finalDesk, _ := GetInputDesktopName()
	log.Printf("[unlock] unlock did not clear lock state (desktop=%q)", finalDesk)
	return false, "解锁未生效，请检查密码/PIN 是否正确，或直接在画面中输入"
}
