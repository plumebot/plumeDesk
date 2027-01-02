//go:build windows

package host

import (
	"context"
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

const unlockAdminSDDL = "D:P(A;;FA;;;SY)(A;;FA;;;BA)"

func isElevatedOrSystem() bool {
	if CanAccessSecureDesktop() {
		return true
	}
	var tok windows.Token
	if err := windows.OpenProcessToken(windows.CurrentProcess(), windows.TOKEN_QUERY, &tok); err != nil {
		return false
	}
	defer tok.Close()
	return tok.IsElevated()
}

func currentUserSIDString() (string, error) {
	var tok windows.Token
	if err := windows.OpenProcessToken(windows.CurrentProcess(), windows.TOKEN_QUERY, &tok); err != nil {
		return "", err
	}
	defer tok.Close()
	u, err := tok.GetTokenUser()
	if err != nil || u == nil || u.User.Sid == nil {
		return "", errors.New("token user SID unavailable")
	}
	return u.User.Sid.String(), nil
}

func restrictUnlockFileACL(path string) error {
	sddl := unlockAdminSDDL
	if !isElevatedOrSystem() {
		if sid, err := currentUserSIDString(); err == nil && sid != "" {
			sddl = "D:P(A;;FA;;;SY)(A;;FA;;;BA)(A;;FA;;;" + sid + ")"
		}
	}
	sd, err := windows.SecurityDescriptorFromString(sddl)
	if err != nil {
		return err
	}
	dacl, _, err := sd.DACL()
	if err != nil || dacl == nil {
		return fmt.Errorf("unlock ACL missing DACL: %w", err)
	}
	return windows.SetNamedSecurityInfo(
		path,
		windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION,
		nil,
		nil,
		dacl,
		nil,
	)
}

func sleepCtx(ctx context.Context, d time.Duration) bool {
	if ctx == nil {
		time.Sleep(d)
		return true
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

// UnlockManager stores an optional Windows unlock PIN/password encrypted locally with DPAPI.
// Credentials are never returned to clients, never sent through the signaling server,
// never copied to the clipboard, and never logged.
type UnlockManager struct {
	mu          sync.Mutex
	filePath    string
	autoUnlock  bool
	configured  bool
	unlocking   bool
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
	if err := restrictUnlockFileACL(m.filePath); err != nil {
		log.Printf("[unlock] restrict ACL on %s failed: %v", m.filePath, err)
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
	return m.UnlockNowContext(context.Background(), injector, overrideSecret)
}

// UnlockNowContext attempts to unlock the local Windows lock screen with cancellation support
// and re-entrancy protection so disconnected sessions stop injecting credentials immediately.
func (m *UnlockManager) UnlockNowContext(ctx context.Context, injector *InputInjector, overrideSecret string) (bool, string) {
	if ctx == nil {
		ctx = context.Background()
	}
	if m == nil || injector == nil {
		return false, "解锁模块未就绪"
	}
	if ctx.Err() != nil {
		return false, "已取消解锁"
	}
	if !IsSessionLocked() {
		return true, "当前桌面未锁屏"
	}
	if !CanAccessSecureDesktop() {
		return false, "请先在被控端开启「无人值守服务」以支持锁屏操控与自动解锁"
	}

	m.mu.Lock()
	if m.unlocking {
		m.mu.Unlock()
		return false, "正在执行解锁，请稍候"
	}
	if !m.lastAttempt.IsZero() && time.Since(m.lastAttempt) < unlockCooldown {
		m.mu.Unlock()
		return false, "操作过于频繁，请 3 秒后重试"
	}
	m.unlocking = true
	m.lastAttempt = time.Now()

	var secretBytes []byte
	var err error
	if overrideSecret != "" {
		secretBytes = []byte(overrideSecret)
	} else {
		secretBytes, err = m.loadSecretBytesLocked()
	}
	m.mu.Unlock()

	defer func() {
		m.mu.Lock()
		m.unlocking = false
		m.mu.Unlock()
	}()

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
		if ctx.Err() != nil {
			return false, "已取消解锁"
		}
		if !IsSessionLocked() {
			return true, "已成功解锁桌面"
		}
		if !sleepCtx(ctx, 100*time.Millisecond) {
			return false, "已取消解锁"
		}
		curDesk, _ = GetInputDesktopName()
	}
	if sawNonWinlogon && strings.EqualFold(curDesk, "Winlogon") {
		if !sleepCtx(ctx, 500*time.Millisecond) {
			return false, "已取消解锁"
		}
	}
	if ctx.Err() != nil {
		return false, "已取消解锁"
	}

	if serr := injector.SyncDesktopNow(); serr != nil {
		log.Printf("[unlock] SyncDesktopNow warning before unlock: %v", serr)
	}
	injector.ReleaseAllKeys()

	// Wake display and dismiss Windows lock screen curtain.
	injector.WakeDisplay()
	injector.MoveRel(2, 0)
	injector.MoveRel(-2, 0)
	if !sleepCtx(ctx, 150*time.Millisecond) {
		return false, "已取消解锁"
	}

	if IsCADRequired() {
		if err := SendSAS(); err != nil {
			log.Printf("[unlock] SendSAS warning: %v", err)
		}
		if !sleepCtx(ctx, 750*time.Millisecond) {
			return false, "已取消解锁"
		}
	} else {
		injector.Key("Space", true)
		if !sleepCtx(ctx, 45*time.Millisecond) {
			injector.Key("Space", false)
			return false, "已取消解锁"
		}
		injector.Key("Space", false)
		if !sleepCtx(ctx, 850*time.Millisecond) {
			return false, "已取消解锁"
		}
	}

	if !IsSessionLocked() {
		_ = injector.SyncDesktopNow()
		log.Printf("[unlock] desktop unlocked")
		return true, "已成功解锁桌面"
	}
	if ctx.Err() != nil {
		return false, "已取消解锁"
	}

	// Clear any pre-existing characters or space captured by the password box.
	injector.Key("ControlLeft", true)
	sleepCtx(ctx, 20*time.Millisecond)
	injector.Key("KeyA", true)
	sleepCtx(ctx, 25*time.Millisecond)
	injector.Key("KeyA", false)
	sleepCtx(ctx, 20*time.Millisecond)
	injector.Key("ControlLeft", false)
	if !sleepCtx(ctx, 40*time.Millisecond) {
		return false, "已取消解锁"
	}
	for n := 0; n < 2; n++ {
		if ctx.Err() != nil {
			return false, "已取消解锁"
		}
		injector.Key("Backspace", true)
		sleepCtx(ctx, 25*time.Millisecond)
		injector.Key("Backspace", false)
		sleepCtx(ctx, 35*time.Millisecond)
	}
	if !sleepCtx(ctx, 80*time.Millisecond) {
		return false, "已取消解锁"
	}

	if !IsSessionLocked() {
		_ = injector.SyncDesktopNow()
		log.Printf("[unlock] desktop unlocked")
		return true, "已成功解锁桌面"
	}
	if ctx.Err() != nil {
		return false, "已取消解锁"
	}

	// Inject secret via paced real VK+ScanCode keystrokes (never via clipboard, never logged).
	injector.TypeSecretBytes(secretBytes, func() bool { return ctx.Err() != nil || !IsSessionLocked() })
	zeroBytes(secretBytes)
	if ctx.Err() != nil {
		return false, "已取消解锁"
	}

	// Allow Windows Hello PIN auto-submit before sending Enter.
	if !sleepCtx(ctx, 350*time.Millisecond) {
		return false, "已取消解锁"
	}
	if IsSessionLocked() && ctx.Err() == nil {
		injector.Key("Enter", true)
		sleepCtx(ctx, 45*time.Millisecond)
		injector.Key("Enter", false)
	}

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if ctx.Err() != nil {
			return false, "已取消解锁"
		}
		if !IsSessionLocked() {
			_ = injector.SyncDesktopNow()
			log.Printf("[unlock] desktop unlocked")
			return true, "已成功解锁桌面"
		}
		if !sleepCtx(ctx, 200*time.Millisecond) {
			return false, "已取消解锁"
		}
	}
	finalDesk, _ := GetInputDesktopName()
	log.Printf("[unlock] unlock did not clear lock state (desktop=%q)", finalDesk)
	return false, "解锁未生效，请检查密码/PIN 是否正确，或直接在画面中输入"
}
