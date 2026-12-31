//go:build windows

package host

import (
	"fmt"
	"log"
	"os"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	genericAllDesktop = 0x10000000
	noActiveSessionID = 0xFFFFFFFF
)

var (
	procOpenInputDesktop = user32.NewProc("OpenInputDesktop")
	procSetThreadDesktop = user32.NewProc("SetThreadDesktop")
	procCloseDesktop     = user32.NewProc("CloseDesktop")
	modAdvapi32          = windows.NewLazySystemDLL("advapi32.dll")
	procSetTokenInfo     = modAdvapi32.NewProc("SetTokenInformation")
	tokenSessionIDClass  = uint32(12) // TokenSessionId
)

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

// SyncInputDesktop attaches the calling thread to the current input desktop (Default/Winlogon/UAC).
func SyncInputDesktop() error {
	hDesk, _, err := procOpenInputDesktop.Call(0, 0, genericAllDesktop)
	if hDesk == 0 {
		return fmt.Errorf("OpenInputDesktop: %w", err)
	}
	ok, _, serr := procSetThreadDesktop.Call(hDesk)
	_, _, _ = procCloseDesktop.Call(hDesk)
	if ok == 0 {
		return fmt.Errorf("SetThreadDesktop: %w", serr)
	}
	return nil
}

// SessionSupervisor spawns and monitors a worker process inside the active console session
// so the host works across lock screens (Winlogon), user switches, and UAC prompts.
type SessionSupervisor struct {
	exePath string
	args    []string

	mu            sync.Mutex
	workerProc    windows.Handle
	workerSession uint32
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
	s.mu.Unlock()

	if proc != 0 {
		if curSess == active && !isProcessExited(proc) {
			return
		}
		s.stopWorker()
	}

	h, err := spawnInSession(s.exePath, s.args, active)
	if err != nil {
		log.Printf("[service] spawn worker in session %d failed: %v", active, err)
		t := time.NewTimer(2 * time.Second)
		select {
		case <-stopCh:
			t.Stop()
		case <-t.C:
		}
		return
	}
	s.mu.Lock()
	s.workerProc = h
	s.workerSession = active
	s.mu.Unlock()
	log.Printf("[service] worker started in session %d", active)
}

func (s *SessionSupervisor) stopWorker() {
	s.mu.Lock()
	h := s.workerProc
	s.workerProc = 0
	s.workerSession = 0
	s.mu.Unlock()
	if h != 0 {
		_ = windows.TerminateProcess(h, 0)
		_, _ = windows.WaitForSingleObject(h, 3000)
		_ = windows.CloseHandle(h)
	}
}

func isProcessExited(h windows.Handle) bool {
	event, err := windows.WaitForSingleObject(h, 0)
	if err != nil {
		return true
	}
	return event == windows.WAIT_OBJECT_0
}

func spawnInSession(exePath string, args []string, sessionID uint32) (windows.Handle, error) {
	token, err := duplicateSystemTokenForSession(sessionID)
	if err != nil {
		// Fallback to logged-on user token when running without SYSTEM token privileges.
		var userTok windows.Token
		if werr := windows.WTSQueryUserToken(sessionID, &userTok); werr != nil {
			return 0, fmt.Errorf("duplicate system token: %v; WTSQueryUserToken: %w", err, werr)
		}
		token = userTok
	}
	defer token.Close()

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

	var si windows.StartupInfo
	si.Cb = uint32(unsafe.Sizeof(si))
	si.Desktop = desktopPtr

	var pi windows.ProcessInformation
	flags := uint32(windows.CREATE_UNICODE_ENVIRONMENT | windows.CREATE_NEW_PROCESS_GROUP)
	if err := windows.CreateProcessAsUser(
		token,
		nil,
		cmdPtr,
		nil,
		nil,
		false,
		flags,
		nil,
		workDirPtr,
		&si,
		&pi,
	); err != nil {
		return 0, fmt.Errorf("CreateProcessAsUser: %w", err)
	}
	_ = windows.CloseHandle(pi.Thread)
	return pi.Process, nil
}

func duplicateSystemTokenForSession(sessionID uint32) (windows.Token, error) {
	var procTok windows.Token
	if err := windows.OpenProcessToken(
		windows.CurrentProcess(),
		windows.TOKEN_DUPLICATE|windows.TOKEN_ASSIGN_PRIMARY|windows.TOKEN_QUERY|windows.TOKEN_ADJUST_DEFAULT|windows.TOKEN_ADJUST_SESSIONID,
		&procTok,
	); err != nil {
		return 0, err
	}
	defer procTok.Close()

	var dup windows.Token
	if err := windows.DuplicateTokenEx(
		procTok,
		windows.MAXIMUM_ALLOWED,
		nil,
		windows.SecurityIdentification,
		windows.TokenPrimary,
		&dup,
	); err != nil {
		return 0, err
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
		return 0, fmt.Errorf("SetTokenInformation(TokenSessionId): %w", err)
	}
	return dup, nil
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
