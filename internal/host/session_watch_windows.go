//go:build windows

package host

import (
	"errors"
	"fmt"
	"log"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

const (
	genericAllDesktop     = 0x10000000
	desktopInputAccess    = 0x000001FF
	desktopReadObjects    = 0x0001
	desktopSwitchDesktop  = 0x0100
	genericRead           = 0x80000000
	maximumAllowed        = 0x02000000
	uoiName               = 2
	noActiveSessionID     = 0xFFFFFFFF
	wtsCurrentServer      = 0
	wtsCurrentSession     = 0xFFFFFFFF
	wtsSessionInfoExClass = 25
	wtsSessionStateLock   = 0
)

var (
	procOpenInputDesktop          = user32.NewProc("OpenInputDesktop")
	procGetThreadDesktop          = user32.NewProc("GetThreadDesktop")
	procSetThreadDesktop          = user32.NewProc("SetThreadDesktop")
	procCloseDesktop              = user32.NewProc("CloseDesktop")
	procGetUserObjectInformationW = user32.NewProc("GetUserObjectInformationW")
	procGetCurrentThreadId        = kernel32.NewProc("GetCurrentThreadId")
	modAdvapi32                   = windows.NewLazySystemDLL("advapi32.dll")
	procSetTokenInfo              = modAdvapi32.NewProc("SetTokenInformation")
	modWtsapi32                   = windows.NewLazySystemDLL("wtsapi32.dll")
	procWTSQuerySessionInfoW      = modWtsapi32.NewProc("WTSQuerySessionInformationW")
	procWTSFreeMemory             = modWtsapi32.NewProc("WTSFreeMemory")
	modSAS                        = windows.NewLazySystemDLL("sas.dll")
	procSendSAS                   = modSAS.NewProc("SendSAS")
	modUserenv                    = windows.NewLazySystemDLL("userenv.dll")
	procCreateEnvironmentBlock    = modUserenv.NewProc("CreateEnvironmentBlock")
	procDestroyEnvironmentBlock   = modUserenv.NewProc("DestroyEnvironmentBlock")
	procLookupPrivilegeValueW     = modAdvapi32.NewProc("LookupPrivilegeValueW")
	procAdjustTokenPrivileges     = modAdvapi32.NewProc("AdjustTokenPrivileges")
	tokenSessionIDClass           = uint32(12) // TokenSessionId
	tokenUIAccessClass            = uint32(26) // TokenUIAccess
	sePrivilegeEnabled            = uint32(0x00000002)
)

type luid struct {
	LowPart  uint32
	HighPart int32
}

type luidAndAttributes struct {
	Luid       luid
	Attributes uint32
}

type tokenPrivileges struct {
	PrivilegeCount uint32
	Privileges     [1]luidAndAttributes
}

func enableProcessPrivilege(name string) bool {
	if procLookupPrivilegeValueW.Find() != nil || procAdjustTokenPrivileges.Find() != nil {
		return false
	}
	var tok windows.Token
	if err := windows.OpenProcessToken(
		windows.CurrentProcess(),
		windows.TOKEN_ADJUST_PRIVILEGES|windows.TOKEN_QUERY,
		&tok,
	); err != nil {
		return false
	}
	defer tok.Close()

	namePtr, err := syscall.UTF16PtrFromString(name)
	if err != nil {
		return false
	}
	var privID luid
	ok, _, _ := procLookupPrivilegeValueW.Call(0, uintptr(unsafe.Pointer(namePtr)), uintptr(unsafe.Pointer(&privID)))
	if ok == 0 {
		return false
	}
	tp := tokenPrivileges{
		PrivilegeCount: 1,
		Privileges: [1]luidAndAttributes{
			{Luid: privID, Attributes: sePrivilegeEnabled},
		},
	}
	aok, _, _ := procAdjustTokenPrivileges.Call(
		uintptr(tok),
		0,
		uintptr(unsafe.Pointer(&tp)),
		unsafe.Sizeof(tp),
		0,
		0,
	)
	return aok != 0
}

func enableServicePrivileges() {
	for _, priv := range []string{
		"SeTcbPrivilege",
		"SeAssignPrimaryTokenPrivilege",
		"SeIncreaseQuotaPrivilege",
		"SeDebugPrivilege",
		"SeSecurityPrivilege",
	} {
		_ = enableProcessPrivilege(priv)
	}
}

// ActiveConsoleSessionID returns the session ID attached to the physical console.
func ActiveConsoleSessionID() uint32 {
	return windows.WTSGetActiveConsoleSessionId()
}

// BuildWorkerArgs strips service subcommands and ensures "-worker" is passed to the session worker.
func BuildWorkerArgs(rawArgs []string) []string {
	out := make([]string, 0, len(rawArgs)+1)
	hasWorker := false
	for _, a := range rawArgs {
		switch strings.ToLower(strings.TrimSpace(a)) {
		case "install", "uninstall", "service", "-service", "--service":
			continue
		case "-worker", "--worker":
			hasWorker = true
			out = append(out, a)
		default:
			out = append(out, a)
		}
	}
	if !hasWorker {
		out = append(out, "-worker")
	}
	return out
}

func desktopName(hDesk uintptr) string {
	if hDesk == 0 {
		return ""
	}
	var buf [128]uint16
	var needed uint32
	ok, _, _ := procGetUserObjectInformationW.Call(
		hDesk,
		uintptr(uoiName),
		uintptr(unsafe.Pointer(&buf[0])),
		uintptr(len(buf)*2-2),
		uintptr(unsafe.Pointer(&needed)),
	)
	if ok == 0 {
		return ""
	}
	return syscall.UTF16ToString(buf[:])
}

// GetThreadDesktopName returns the desktop name currently bound to the calling OS thread.
func GetThreadDesktopName() string {
	tid, _, _ := procGetCurrentThreadId.Call()
	hDesk, _, _ := procGetThreadDesktop.Call(tid)
	return desktopName(hDesk)
}

// openInputDesktopForInput opens the current input desktop with rights that allow SendInput.
// Never fall back to read-only rights: SetThreadDesktop accepts them, but SendInput then fails with ERROR_ACCESS_DENIED (5).
func openInputDesktopForInput() (uintptr, error) {
	var lastErr error
	for _, access := range []uintptr{genericAllDesktop, maximumAllowed, desktopInputAccess} {
		hDesk, _, err := procOpenInputDesktop.Call(0, 0, access)
		if hDesk != 0 {
			return hDesk, nil
		}
		lastErr = err
	}
	return 0, fmt.Errorf("OpenInputDesktop: %w", lastErr)
}

// ThreadDesktopSwitcher tracks an OS-locked thread's active input desktop handle so that
// old handles are closed only after switching away (CloseDesktop fails with ERROR_BUSY while active).
type ThreadDesktopSwitcher struct {
	origDesk  uintptr
	ownedDesk uintptr
	synced    bool
}

// Sync attaches the calling OS thread to the current input desktop with input-capable rights.
// When force is true, it always re-opens and re-attaches even if the desktop name matches.
func (s *ThreadDesktopSwitcher) Sync(force bool) error {
	if s.origDesk == 0 {
		tid, _, _ := procGetCurrentThreadId.Call()
		s.origDesk, _, _ = procGetThreadDesktop.Call(tid)
	}
	hDesk, err := openInputDesktopForInput()
	if err != nil {
		return err
	}
	inName := desktopName(hDesk)
	curName := GetThreadDesktopName()
	if !force && s.synced && inName != "" && strings.EqualFold(inName, curName) {
		_, _, _ = procCloseDesktop.Call(hDesk)
		return nil
	}
	ok, _, serr := procSetThreadDesktop.Call(hDesk)
	if ok == 0 {
		_, _, _ = procCloseDesktop.Call(hDesk)
		return fmt.Errorf("SetThreadDesktop(%s): %w", inName, serr)
	}
	if s.ownedDesk != 0 && s.ownedDesk != hDesk {
		_, _, _ = procCloseDesktop.Call(s.ownedDesk)
	}
	s.ownedDesk = hDesk
	s.synced = true
	return nil
}

// Close restores the thread's original desktop (when known) and closes any owned desktop handle.
func (s *ThreadDesktopSwitcher) Close() {
	if s.ownedDesk == 0 {
		return
	}
	if s.origDesk != 0 && s.origDesk != s.ownedDesk {
		_, _, _ = procSetThreadDesktop.Call(s.origDesk)
	}
	_, _, _ = procCloseDesktop.Call(s.ownedDesk)
	s.ownedDesk = 0
	s.synced = false
}

var (
	threadDeskMu     sync.Mutex
	threadOwnedDesks = make(map[uint32]uintptr)
	threadOrigDesks  = make(map[uint32]uintptr)
)

func attachThreadDesktopOwned(hDesk uintptr, inName string) error {
	tidRaw, _, _ := procGetCurrentThreadId.Call()
	tid := uint32(tidRaw)
	threadDeskMu.Lock()
	if _, exists := threadOrigDesks[tid]; !exists {
		if orig, _, _ := procGetThreadDesktop.Call(tidRaw); orig != 0 {
			threadOrigDesks[tid] = orig
		}
	}
	prev := threadOwnedDesks[tid]
	threadDeskMu.Unlock()

	ok, _, serr := procSetThreadDesktop.Call(hDesk)
	if ok == 0 {
		_, _, _ = procCloseDesktop.Call(hDesk)
		if inName != "" {
			return fmt.Errorf("SetThreadDesktop(%s): %w", inName, serr)
		}
		return fmt.Errorf("SetThreadDesktop: %w", serr)
	}

	threadDeskMu.Lock()
	threadOwnedDesks[tid] = hDesk
	threadDeskMu.Unlock()
	if prev != 0 && prev != hDesk {
		_, _, _ = procCloseDesktop.Call(prev)
	}
	return nil
}

// ReleaseThreadInputDesktop restores the calling thread's original desktop and closes its owned handle.
func ReleaseThreadInputDesktop() {
	tidRaw, _, _ := procGetCurrentThreadId.Call()
	tid := uint32(tidRaw)
	threadDeskMu.Lock()
	owned := threadOwnedDesks[tid]
	orig := threadOrigDesks[tid]
	delete(threadOwnedDesks, tid)
	delete(threadOrigDesks, tid)
	threadDeskMu.Unlock()
	if owned != 0 {
		if orig != 0 && orig != owned {
			_, _, _ = procSetThreadDesktop.Call(orig)
		}
		_, _, _ = procCloseDesktop.Call(owned)
	}
}

// GetInputDesktopName returns the name of the current active input desktop (Default/Winlogon/UAC).
func GetInputDesktopName() (string, error) {
	hDesk, _, err := procOpenInputDesktop.Call(0, 0, maximumAllowed)
	if hDesk == 0 {
		hDesk, _, err = procOpenInputDesktop.Call(0, 0, genericRead|desktopReadObjects|desktopSwitchDesktop)
	}
	if hDesk == 0 {
		return "", fmt.Errorf("OpenInputDesktop: %w", err)
	}
	name := desktopName(hDesk)
	_, _, _ = procCloseDesktop.Call(hDesk)
	return name, nil
}

// SyncInputDesktop attaches the calling thread to the current input desktop (Default/Winlogon/UAC).
func SyncInputDesktop() error {
	hDesk, err := openInputDesktopForInput()
	if err != nil {
		return err
	}
	return attachThreadDesktopOwned(hDesk, "")
}

// SyncInputDesktopIfChanged switches the calling thread's desktop only when it differs from the input desktop.
func SyncInputDesktopIfChanged() error {
	hDesk, err := openInputDesktopForInput()
	if err != nil {
		return err
	}
	inName := desktopName(hDesk)
	curName := GetThreadDesktopName()
	if inName != "" && strings.EqualFold(inName, curName) {
		_, _, _ = procCloseDesktop.Call(hDesk)
		return nil
	}
	return attachThreadDesktopOwned(hDesk, inName)
}

// IsCADRequired reports whether Windows policy requires Ctrl+Alt+Del before showing the sign-in box.
func IsCADRequired() bool {
	const keyPath = `SOFTWARE\Microsoft\Windows\CurrentVersion\Policies\System`
	k, err := registry.OpenKey(registry.LOCAL_MACHINE, keyPath, registry.QUERY_VALUE)
	if err != nil {
		return false
	}
	defer k.Close()
	val, _, err := k.GetIntegerValue("DisableCAD")
	return err == nil && val == 0
}

// IsSessionLocked reports whether the current interactive console session is locked (Winlogon).
func IsSessionLocked() bool {
	if procWTSQuerySessionInfoW.Find() == nil {
		var buf *byte
		var bytesReturned uint32
		ok, _, _ := procWTSQuerySessionInfoW.Call(
			wtsCurrentServer,
			wtsCurrentSession,
			wtsSessionInfoExClass,
			uintptr(unsafe.Pointer(&buf)),
			uintptr(unsafe.Pointer(&bytesReturned)),
		)
		if ok != 0 && buf != nil {
			defer procWTSFreeMemory.Call(uintptr(unsafe.Pointer(buf)))
			// WTSINFOEXW layout on amd64: Level (4B) + pad (4B) + WTSINFOEX_LEVEL1_W:
			// SessionId (4B), SessionState (4B), SessionFlags (4B) -> offset 16.
			if bytesReturned >= 20 {
				level := *(*uint32)(unsafe.Pointer(buf))
				if level == 1 {
					sessionFlags := *(*int32)(unsafe.Add(unsafe.Pointer(buf), 16))
					if sessionFlags == wtsSessionStateLock {
						return true
					}
					// Confirm via input desktop name as well when flag says unlocked/unknown.
				}
			}
		}
	}
	name, err := GetInputDesktopName()
	if err != nil {
		// Non-SYSTEM process gets ERROR_ACCESS_DENIED when Winlogon/UAC secure desktop is active.
		if errors.Is(err, syscall.ERROR_ACCESS_DENIED) {
			return true
		}
		return false
	}
	return strings.EqualFold(name, "Winlogon")
}

var (
	secureDesktopOnce sync.Once
	secureDesktopOK   bool
)

// CanAccessSecureDesktop reports whether this process is privileged enough to interact with Winlogon/UAC.
// Only LocalSystem guarantees access to the secure desktop, UIAccess overlays, and elevated windows (e.g. Task Manager).
// The result is cached for the lifetime of the process.
func CanAccessSecureDesktop() bool {
	secureDesktopOnce.Do(func() {
		secureDesktopOK = checkCanAccessSecureDesktop()
	})
	return secureDesktopOK
}

func checkCanAccessSecureDesktop() bool {
	var tok windows.Token
	if err := windows.OpenProcessToken(windows.CurrentProcess(), windows.TOKEN_QUERY, &tok); err != nil {
		return false
	}
	defer tok.Close()
	u, err := tok.GetTokenUser()
	if err != nil || u == nil || u.User.Sid == nil {
		return false
	}
	return u.User.Sid.IsWellKnown(windows.WinLocalSystemSid)
}

// SendSAS triggers the Windows Secure Attention Sequence (Ctrl+Alt+Del) via sas.dll.
// Requires running as SYSTEM service with SoftwareSASGeneration policy enabled.
func SendSAS() error {
	if err := modSAS.Load(); err != nil {
		return fmt.Errorf("load sas.dll: %w", err)
	}
	if err := procSendSAS.Find(); err != nil {
		return fmt.Errorf("find SendSAS: %w", err)
	}
	_, _, _ = procSendSAS.Call(0) // AsUser = FALSE (service)
	return nil
}

// workerCreationFlags returns Win32 process creation flags that prevent console/terminal flicker.
func workerCreationFlags() uint32 {
	return windows.CREATE_UNICODE_ENVIRONMENT | windows.CREATE_NEW_PROCESS_GROUP | windows.CREATE_NO_WINDOW
}

// calcWorkerRestartBackoff computes exponential backoff for quick worker exits (2s -> 4s -> 8s -> 15s -> 30s).
func calcWorkerRestartBackoff(quickExits int) time.Duration {
	switch {
	case quickExits <= 1:
		return 2 * time.Second
	case quickExits == 2:
		return 4 * time.Second
	case quickExits == 3:
		return 8 * time.Second
	case quickExits == 4:
		return 15 * time.Second
	default:
		return 30 * time.Second
	}
}

const WorkerStopEventEnv = "PLUME_WORKER_STOP_EVENT"

var workerStopEventSeq atomic.Uint64

func createWorkerStopEvent() (windows.Handle, string, error) {
	var sa *windows.SecurityAttributes
	if sd, err := windows.SecurityDescriptorFromString("D:(A;;GA;;;SY)(A;;GA;;;BA)(A;;0x00100000;;;AU)"); err == nil {
		sa = &windows.SecurityAttributes{
			Length:             uint32(unsafe.Sizeof(windows.SecurityAttributes{})),
			SecurityDescriptor: sd,
		}
	}
	seq := workerStopEventSeq.Add(1)
	pid := os.Getpid()
	for _, prefix := range []string{`Global\`, `Local\`} {
		name := fmt.Sprintf("%sPlumeDeskWorkerStop_%d_%d", prefix, pid, seq)
		namePtr, err := windows.UTF16PtrFromString(name)
		if err != nil {
			continue
		}
		h, err := windows.CreateEvent(sa, 1, 0, namePtr)
		if err == nil && h != 0 {
			return h, name, nil
		}
	}
	return 0, "", errors.New("CreateEvent for worker stop failed")
}

func appendUnicodeEnvVar(base *uint16, kv string) []uint16 {
	var out []uint16
	if base != nil {
		// Walk double-NUL-terminated UTF-16 environment block.
		p := unsafe.Pointer(base)
		offset := 0
		const maxEnvUnits = 1 << 16
		for offset < maxEnvUnits {
			ch := *(*uint16)(unsafe.Add(p, offset*2))
			if ch == 0 {
				if offset == 0 {
					break
				}
				prev := *(*uint16)(unsafe.Add(p, (offset-1)*2))
				if prev == 0 {
					break
				}
			}
			out = append(out, ch)
			offset++
		}
	}
	if len(out) > 0 && out[len(out)-1] != 0 {
		out = append(out, 0)
	}
	entry, err := windows.UTF16FromString(kv)
	if err == nil {
		out = append(out, entry...)
	}
	out = append(out, 0)
	return out
}

// SessionSupervisor spawns and monitors a worker process inside the active console session
// so the host works across lock screens (Winlogon), user switches, and UAC prompts.
type SessionSupervisor struct {
	exePath string
	args    []string

	mu                    sync.Mutex
	workerProc            windows.Handle
	workerStopEvent       windows.Handle
	workerSession         uint32
	workerStartedAt       time.Time
	consecutiveQuickExits int
	nextSpawnAfter        time.Time
}

// NewSessionSupervisor creates a supervisor for exePath with raw service args.
func NewSessionSupervisor(exePath string, rawArgs []string) *SessionSupervisor {
	return &SessionSupervisor{
		exePath: exePath,
		args:    BuildWorkerArgs(rawArgs),
	}
}

// Run blocks until stopCh is closed, keeping a worker alive in the active console session.
func (s *SessionSupervisor) Run(stopCh <-chan struct{}, sessionChangeCh <-chan struct{}) {
	defer s.stopWorker()

	ticker := time.NewTicker(1500 * time.Millisecond)
	defer ticker.Stop()

	s.ensureWorker(stopCh)

	for {
		select {
		case <-stopCh:
			return
		case <-sessionChangeCh:
			s.mu.Lock()
			s.consecutiveQuickExits = 0
			s.nextSpawnAfter = time.Time{}
			s.mu.Unlock()
			s.ensureWorker(stopCh)
		case <-ticker.C:
			s.ensureWorker(stopCh)
		}
	}
}

func (s *SessionSupervisor) ensureWorker(stopCh <-chan struct{}) {
	active := ActiveConsoleSessionID()
	if active == noActiveSessionID {
		return
	}

	s.mu.Lock()
	proc := s.workerProc
	curSess := s.workerSession
	startedAt := s.workerStartedAt
	nextAfter := s.nextSpawnAfter
	s.mu.Unlock()

	if proc != 0 {
		if curSess == active && !isProcessExited(proc) {
			if !startedAt.IsZero() && time.Since(startedAt) >= 15*time.Second {
				s.mu.Lock()
				s.consecutiveQuickExits = 0
				s.nextSpawnAfter = time.Time{}
				s.mu.Unlock()
			}
			return
		}
		var exitCode uint32
		if isProcessExited(proc) {
			_ = windows.GetExitCodeProcess(proc, &exitCode)
			uptime := time.Since(startedAt)
			if curSess == active && uptime < 10*time.Second {
				s.mu.Lock()
				s.consecutiveQuickExits++
				delay := calcWorkerRestartBackoff(s.consecutiveQuickExits)
				s.nextSpawnAfter = time.Now().Add(delay)
				quick := s.consecutiveQuickExits
				s.mu.Unlock()
				log.Printf("[service] worker exited quickly (code=%d uptime=%v count=%d), retrying in %v", exitCode, uptime.Round(time.Millisecond), quick, delay)
			} else {
				log.Printf("[service] worker exited (code=%d uptime=%v session=%d active=%d)", exitCode, uptime.Round(time.Millisecond), curSess, active)
				s.mu.Lock()
				s.consecutiveQuickExits = 0
				s.nextSpawnAfter = time.Time{}
				s.mu.Unlock()
			}
		}
		s.stopWorker()
		s.mu.Lock()
		nextAfter = s.nextSpawnAfter
		s.mu.Unlock()
	}

	if !nextAfter.IsZero() && time.Now().Before(nextAfter) {
		return
	}

	stopEv, stopEvName, evErr := createWorkerStopEvent()
	if evErr != nil {
		log.Printf("[service] create worker stop event warning: %v", evErr)
	}
	h, err := spawnInSession(s.exePath, s.args, active, stopEvName)
	if err != nil {
		if stopEv != 0 {
			_ = windows.CloseHandle(stopEv)
		}
		s.mu.Lock()
		s.consecutiveQuickExits++
		delay := calcWorkerRestartBackoff(s.consecutiveQuickExits)
		s.nextSpawnAfter = time.Now().Add(delay)
		quick := s.consecutiveQuickExits
		s.mu.Unlock()
		log.Printf("[service] spawn worker in session %d failed (count=%d): %v (retrying in %v)", active, quick, err, delay)
		t := time.NewTimer(delay)
		select {
		case <-stopCh:
			t.Stop()
		case <-t.C:
		}
		return
	}
	s.mu.Lock()
	s.workerProc = h
	s.workerStopEvent = stopEv
	s.workerSession = active
	s.workerStartedAt = time.Now()
	s.nextSpawnAfter = time.Time{}
	s.mu.Unlock()
	log.Printf("[service] worker started in session %d", active)
}

func (s *SessionSupervisor) stopWorker() {
	s.mu.Lock()
	h := s.workerProc
	ev := s.workerStopEvent
	s.workerProc = 0
	s.workerStopEvent = 0
	s.workerSession = 0
	s.workerStartedAt = time.Time{}
	s.mu.Unlock()
	if h != 0 {
		if ev != 0 {
			_ = windows.SetEvent(ev)
		}
		if res, _ := windows.WaitForSingleObject(h, 2500); res != windows.WAIT_OBJECT_0 {
			_ = windows.TerminateProcess(h, 0)
			_, _ = windows.WaitForSingleObject(h, 3000)
		}
		_ = windows.CloseHandle(h)
	}
	if ev != 0 {
		_ = windows.CloseHandle(ev)
	}
}

func isProcessExited(h windows.Handle) bool {
	event, err := windows.WaitForSingleObject(h, 0)
	if err != nil {
		return true
	}
	return event == windows.WAIT_OBJECT_0
}

func createEnvBlockForToken(token windows.Token) *uint16 {
	if procCreateEnvironmentBlock.Find() != nil || procDestroyEnvironmentBlock.Find() != nil {
		return nil
	}
	var env *uint16
	ok, _, _ := procCreateEnvironmentBlock.Call(uintptr(unsafe.Pointer(&env)), uintptr(token), 0)
	if ok == 0 {
		return nil
	}
	return env
}

func destroyEnvBlock(env *uint16) {
	if env != nil {
		_, _, _ = procDestroyEnvironmentBlock.Call(uintptr(unsafe.Pointer(env)))
	}
}

func spawnInSession(exePath string, args []string, sessionID uint32, stopEventName string) (windows.Handle, error) {
	isSystem := false
	uiAccessOK := false
	token, uiOK, err := duplicateSystemTokenForSession(sessionID)
	if err == nil {
		isSystem = true
		uiAccessOK = uiOK
	} else {
		log.Printf("[service] duplicateSystemTokenForSession(%d) failed: %v; falling back to WTSQueryUserToken", sessionID, err)
		// Fallback to logged-on user token when running without SYSTEM token privileges.
		var userTok windows.Token
		if werr := windows.WTSQueryUserToken(sessionID, &userTok); werr != nil {
			return 0, fmt.Errorf("duplicate system token: %v; WTSQueryUserToken: %w", err, werr)
		}
		token = userTok
	}
	defer token.Close()
	log.Printf("[service] spawning worker in session %d (system=%v uiAccess=%v)", sessionID, isSystem, uiAccessOK)

	cmdLine := quoteArg(exePath)
	for _, a := range args {
		cmdLine += " " + quoteArg(a)
	}
	cmdPtr, err := windows.UTF16PtrFromString(cmdLine)
	if err != nil {
		return 0, err
	}
	desktopPtr, _ := windows.UTF16PtrFromString(`winsta0\default`)
	workDirPtr, _ := windows.UTF16PtrFromString(dirOfExe(exePath))

	envBlock := createEnvBlockForToken(token)
	defer destroyEnvBlock(envBlock)
	var childEnv *uint16 = envBlock
	var mergedEnv []uint16
	if stopEventName != "" {
		mergedEnv = appendUnicodeEnvVar(envBlock, WorkerStopEventEnv+"="+stopEventName)
		if len(mergedEnv) > 0 {
			childEnv = &mergedEnv[0]
		}
	}

	var si windows.StartupInfo
	si.Cb = uint32(unsafe.Sizeof(si))
	si.Desktop = desktopPtr
	si.Flags = windows.STARTF_USESHOWWINDOW
	si.ShowWindow = windows.SW_HIDE

	var pi windows.ProcessInformation
	flags := workerCreationFlags()
	if err := windows.CreateProcessAsUser(
		token,
		nil,
		cmdPtr,
		nil,
		nil,
		false,
		flags,
		childEnv,
		workDirPtr,
		&si,
		&pi,
	); err != nil {
		return 0, fmt.Errorf("CreateProcessAsUser: %w", err)
	}
	_ = windows.CloseHandle(pi.Thread)
	return pi.Process, nil
}

func duplicateSystemTokenForSession(sessionID uint32) (windows.Token, bool, error) {
	enableServicePrivileges()

	var procTok windows.Token
	if err := windows.OpenProcessToken(
		windows.CurrentProcess(),
		windows.TOKEN_DUPLICATE|windows.TOKEN_ASSIGN_PRIMARY|windows.TOKEN_QUERY|windows.TOKEN_ADJUST_DEFAULT|windows.TOKEN_ADJUST_SESSIONID|windows.TOKEN_ADJUST_PRIVILEGES,
		&procTok,
	); err != nil {
		return 0, false, err
	}
	defer procTok.Close()

	var dup windows.Token
	if err := windows.DuplicateTokenEx(
		procTok,
		windows.MAXIMUM_ALLOWED,
		nil,
		windows.SecurityImpersonation,
		windows.TokenPrimary,
		&dup,
	); err != nil {
		return 0, false, err
	}

	sid := sessionID
	ok, _, err := procSetTokenInfo.Call(
		uintptr(dup),
		uintptr(tokenSessionIDClass),
		uintptr(unsafe.Pointer(&sid)),
		unsafe.Sizeof(sid),
	)
	if ok == 0 {
		_ = dup.Close()
		return 0, false, fmt.Errorf("SetTokenInformation(TokenSessionId): %w", err)
	}

	uiAccess := uint32(1)
	uiOK := false
	uok, _, uerr := procSetTokenInfo.Call(
		uintptr(dup),
		uintptr(tokenUIAccessClass),
		uintptr(unsafe.Pointer(&uiAccess)),
		unsafe.Sizeof(uiAccess),
	)
	if uok != 0 {
		uiOK = true
	} else {
		log.Printf("[service] warning: SetTokenInformation(TokenUIAccess) failed: %v", uerr)
	}
	return dup, uiOK, nil
}

func quoteArg(s string) string {
	return syscall.EscapeArg(s)
}

func dirOfExe(exePath string) string {
	if idx := strings.LastIndexAny(exePath, `\/`); idx > 0 {
		return exePath[:idx]
	}
	wd, _ := os.Getwd()
	return wd
}
