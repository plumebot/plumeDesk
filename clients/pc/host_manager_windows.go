//go:build windows

package main

import (
	"bufio"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"
)

const (
	seeMaskNoCloseProcess = 0x00000040
	waitInfinite          = 0xFFFFFFFF
	createNoWindowFlag    = 0x08000000

	scManagerConnect    = 0x0001
	serviceQueryStatus  = 0x0004
	serviceStateRunning = 0x00000004
)

type winServiceStatus struct {
	ServiceType             uint32
	CurrentState            uint32
	ControlsAccepted        uint32
	Win32ExitCode           uint32
	ServiceSpecificExitCode uint32
	CheckPoint              uint32
	WaitHint                uint32
}

var (
	modAdvapi32             = syscall.NewLazyDLL("advapi32.dll")
	procOpenSCManagerW      = modAdvapi32.NewProc("OpenSCManagerW")
	procOpenServiceW        = modAdvapi32.NewProc("OpenServiceW")
	procQueryServiceStatus  = modAdvapi32.NewProc("QueryServiceStatus")
	procCloseServiceHandle  = modAdvapi32.NewProc("CloseServiceHandle")
)

type shellExecuteInfoW struct {
	CbSize       uint32
	FMask        uint32
	HWnd         syscall.Handle
	LpVerb       *uint16
	LpFile       *uint16
	LpParameters *uint16
	LpDirectory  *uint16
	NShow        int32
	HInstApp     syscall.Handle
	LpIDList     uintptr
	LpClass      *uint16
	HkeyClass    syscall.Handle
	DwHotKey     uint32
	HIcon        syscall.Handle
	HProcess     syscall.Handle
}

type hostManager struct {
	mu         sync.Mutex
	cmd        *exec.Cmd
	waitDone   chan struct{}
	starting   bool
	running    bool
	pid        int
	lastLog    string
	serverURL  string
	deviceName string
	lastErr    string
	onStatus   func(LocalHostStatus)
}

func newHostManager() *hostManager {
	return &hostManager{
		lastLog: "未启动本机被控",
	}
}

func (m *hostManager) SetStatusHandler(fn func(LocalHostStatus)) {
	m.mu.Lock()
	m.onStatus = fn
	m.mu.Unlock()
}

func (m *hostManager) emitStatus() {
	m.mu.Lock()
	fn := m.onStatus
	m.mu.Unlock()
	if fn != nil {
		fn(m.Status())
	}
}

func findHostExe() (string, error) {
	exe, err := os.Executable()
	if err == nil {
		dir := filepath.Dir(exe)
		candidates := []string{
			filepath.Join(dir, "plume-host.exe"),
			filepath.Join(dir, "..", "..", "build", "plume-host.exe"),
		}
		for _, c := range candidates {
			if st, serr := os.Stat(c); serr == nil && !st.IsDir() {
				if abs, aerr := filepath.Abs(c); aerr == nil {
					return abs, nil
				}
				return c, nil
			}
		}
	}
	return "", fmt.Errorf("未找到 plume-host.exe，请确保与 PlumeDesk.exe 位于同一目录")
}

func toWSURL(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "ws://127.0.0.1:8443/ws"
	}
	if !strings.Contains(s, "://") {
		s = "ws://" + s
	}
	u, err := url.Parse(s)
	if err != nil || u.Host == "" {
		return "ws://" + strings.TrimRight(raw, "/") + "/ws"
	}
	switch strings.ToLower(u.Scheme) {
	case "https":
		u.Scheme = "wss"
	case "http":
		u.Scheme = "ws"
	case "ws", "wss":
		u.Scheme = strings.ToLower(u.Scheme)
	default:
		u.Scheme = "ws"
	}
	p := strings.TrimRight(u.Path, "/")
	if !strings.HasSuffix(p, "/ws") {
		u.Path = p + "/ws"
	} else {
		u.Path = p
	}
	return u.String()
}

func queryHostServiceState() (installed bool, running bool) {
	scm, _, _ := procOpenSCManagerW.Call(0, 0, scManagerConnect)
	if scm == 0 {
		return false, false
	}
	defer procCloseServiceHandle.Call(scm)

	namePtr, err := syscall.UTF16PtrFromString("PlumeDeskHost")
	if err != nil {
		return false, false
	}
	svc, _, _ := procOpenServiceW.Call(scm, uintptr(unsafe.Pointer(namePtr)), serviceQueryStatus)
	if svc == 0 {
		return false, false
	}
	defer procCloseServiceHandle.Call(svc)

	var st winServiceStatus
	ok, _, _ := procQueryServiceStatus.Call(svc, uintptr(unsafe.Pointer(&st)))
	if ok == 0 {
		return true, false
	}
	return true, st.CurrentState == serviceStateRunning
}

func isHostServiceInstalled() bool {
	installed, _ := queryHostServiceState()
	return installed
}

func isHostServiceRunning() bool {
	_, running := queryHostServiceState()
	return running
}

func readLastServiceLogLine() string {
	candidates := []string{}
	if pd := strings.TrimSpace(os.Getenv("ProgramData")); pd != "" {
		candidates = append(candidates, filepath.Join(pd, "PlumeDesk", "host-service.log"))
	}
	candidates = append(candidates, filepath.Join(os.TempDir(), "PlumeDesk-host-service.log"))

	for _, p := range candidates {
		f, err := os.Open(p)
		if err != nil {
			continue
		}
		info, err := f.Stat()
		if err != nil || info.Size() == 0 {
			_ = f.Close()
			continue
		}
		const maxTail = int64(4096)
		off := int64(0)
		if info.Size() > maxTail {
			off = info.Size() - maxTail
		}
		buf := make([]byte, info.Size()-off)
		n, _ := f.ReadAt(buf, off)
		_ = f.Close()
		if n <= 0 {
			continue
		}
		lines := strings.Split(strings.TrimSpace(string(buf[:n])), "\n")
		for i := len(lines) - 1; i >= 0; i-- {
			line := strings.TrimSpace(lines[i])
			if line != "" {
				return line
			}
		}
	}
	return ""
}

func (m *hostManager) Status() LocalHostStatus {
	svcInstalled, svcRunning := queryHostServiceState()
	m.mu.Lock()
	lastLog := m.lastLog
	running := m.running
	pid := m.pid
	serverURL := m.serverURL
	deviceName := m.deviceName
	lastErr := m.lastErr
	m.mu.Unlock()

	if !running && svcRunning {
		lastLog = "无人值守服务运行中（SYSTEM + UIAccess · 支持锁屏解锁与任务管理器控制）"
		if tail := readLastServiceLogLine(); tail != "" {
			if len(tail) > 120 {
				tail = tail[:120] + "..."
			}
			lastLog = lastLog + " · " + tail
		}
	} else if !running && svcInstalled && !svcRunning {
		lastLog = "无人值守服务已安装但未运行，请重新开启无人值守服务"
	}

	return LocalHostStatus{
		Running:          running || svcRunning,
		ServiceInstalled: svcInstalled,
		ServiceRunning:   svcRunning,
		PID:              pid,
		LastLog:          lastLog,
		ServerURL:        serverURL,
		DeviceName:       deviceName,
		Error:            lastErr,
	}
}

func (m *hostManager) Start(serverURL, hostToken, deviceName string, insecure bool) (LocalHostStatus, error) {
	if isHostServiceRunning() {
		// Never spawn a competing user-mode host when the SYSTEM unattended service is active.
		return m.Status(), nil
	}
	m.mu.Lock()
	if m.starting || (m.running && m.cmd != nil && m.cmd.Process != nil) {
		m.mu.Unlock()
		return m.Status(), nil
	}
	m.starting = true
	m.mu.Unlock()

	clearStarting := func() {
		m.mu.Lock()
		m.starting = false
		m.mu.Unlock()
	}

	hostExe, err := findHostExe()
	if err != nil {
		clearStarting()
		return m.Status(), err
	}
	wsURL := toWSURL(serverURL)
	args := []string{"-server", wsURL}
	if strings.TrimSpace(deviceName) != "" {
		args = append(args, "-name", strings.TrimSpace(deviceName))
	}
	if insecure {
		args = append(args, "-insecure")
	}

	cmd := exec.Command(hostExe, args...)
	cmd.Dir = filepath.Dir(hostExe)
	cmd.SysProcAttr = &syscall.SysProcAttr{
		HideWindow:    true,
		CreationFlags: createNoWindowFlag,
	}
	cmd.Env = append(os.Environ(), "PLUME_PASSWORD="+hostToken)

	stdout, _ := cmd.StdoutPipe()
	stderr, _ := cmd.StderrPipe()

	if err := cmd.Start(); err != nil {
		m.mu.Lock()
		m.starting = false
		m.lastErr = err.Error()
		m.lastLog = "启动失败: " + err.Error()
		m.mu.Unlock()
		m.emitStatus()
		return m.Status(), err
	}

	waitDone := make(chan struct{})
	m.mu.Lock()
	m.starting = false
	m.cmd = cmd
	m.waitDone = waitDone
	m.running = true
	m.pid = cmd.Process.Pid
	m.serverURL = wsURL
	m.deviceName = deviceName
	m.lastErr = ""
	m.lastLog = fmt.Sprintf("被控进程已启动 (PID %d) → %s", cmd.Process.Pid, wsURL)
	m.mu.Unlock()
	m.emitStatus()

	var logWG sync.WaitGroup
	readLog := func(r io.Reader) {
		defer logWG.Done()
		if r == nil {
			return
		}
		sc := bufio.NewScanner(r)
		for sc.Scan() {
			line := strings.TrimSpace(sc.Text())
			if line == "" {
				continue
			}
			m.mu.Lock()
			if m.cmd == cmd {
				m.lastLog = line
			}
			m.mu.Unlock()
		}
	}
	logWG.Add(2)
	go readLog(stdout)
	go readLog(stderr)

	go func() {
		defer close(waitDone)
		logWG.Wait()
		werr := cmd.Wait()
		m.mu.Lock()
		if m.cmd == cmd {
			m.cmd = nil
			m.waitDone = nil
			m.running = false
			m.pid = 0
			if werr != nil {
				m.lastErr = werr.Error()
				m.lastLog = "被控进程已退出: " + werr.Error()
			} else {
				m.lastLog = "被控进程已停止"
			}
		}
		m.mu.Unlock()
		m.emitStatus()
	}()

	return m.Status(), nil
}

func (m *hostManager) Stop() (LocalHostStatus, error) {
	m.mu.Lock()
	cmd := m.cmd
	waitDone := m.waitDone
	m.cmd = nil
	m.waitDone = nil
	m.running = false
	m.pid = 0
	m.lastLog = "被控进程已停止"
	m.mu.Unlock()

	if cmd == nil && isHostServiceRunning() {
		return m.Status(), fmt.Errorf("无人值守服务正在运行，请关闭「无人值守服务」开关以停止被控")
	}

	if cmd != nil && cmd.Process != nil {
		_ = cmd.Process.Kill()
		if waitDone != nil {
			select {
			case <-waitDone:
			case <-time.After(3 * time.Second):
			}
		}
	}
	m.emitStatus()
	return m.Status(), nil
}

var (
	modShell32          = syscall.NewLazyDLL("shell32.dll")
	procShellExecuteExW = modShell32.NewProc("ShellExecuteExW")
)

func rejectControlChars(s string) error {
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return fmt.Errorf("参数包含非法控制字符")
		}
	}
	return nil
}

func shellExecuteRunAsWait(exe, params string) error {
	verb, err := syscall.UTF16PtrFromString("runas")
	if err != nil {
		return err
	}
	file, err := syscall.UTF16PtrFromString(exe)
	if err != nil {
		return err
	}
	args, err := syscall.UTF16PtrFromString(params)
	if err != nil {
		return err
	}
	dir, err := syscall.UTF16PtrFromString(filepath.Dir(exe))
	if err != nil {
		return err
	}
	sei := shellExecuteInfoW{
		CbSize:       uint32(unsafe.Sizeof(shellExecuteInfoW{})),
		FMask:        seeMaskNoCloseProcess,
		LpVerb:       verb,
		LpFile:       file,
		LpParameters: args,
		LpDirectory:  dir,
		NShow:        0, // SW_HIDE
	}
	ok, _, callErr := procShellExecuteExW.Call(uintptr(unsafe.Pointer(&sei)))
	if ok == 0 {
		return fmt.Errorf("UAC 提权启动失败: %v", callErr)
	}
	if sei.HProcess != 0 {
		defer syscall.CloseHandle(sei.HProcess)
		_, _ = syscall.WaitForSingleObject(sei.HProcess, 60000)
		var exitCode uint32
		if err := syscall.GetExitCodeProcess(sei.HProcess, &exitCode); err == nil && exitCode != 0 {
			return fmt.Errorf("提权操作失败 (exit=%d)", exitCode)
		}
	}
	return nil
}

func shellExecuteRunAsNoWait(exe, params string) error {
	verb, err := syscall.UTF16PtrFromString("runas")
	if err != nil {
		return err
	}
	file, err := syscall.UTF16PtrFromString(exe)
	if err != nil {
		return err
	}
	args, err := syscall.UTF16PtrFromString(params)
	if err != nil {
		return err
	}
	dir, err := syscall.UTF16PtrFromString(filepath.Dir(exe))
	if err != nil {
		return err
	}
	sei := shellExecuteInfoW{
		CbSize:       uint32(unsafe.Sizeof(shellExecuteInfoW{})),
		FMask:        0,
		LpVerb:       verb,
		LpFile:       file,
		LpParameters: args,
		LpDirectory:  dir,
		NShow:        0, // SW_HIDE
	}
	ok, _, callErr := procShellExecuteExW.Call(uintptr(unsafe.Pointer(&sei)))
	if ok == 0 {
		return fmt.Errorf("UAC 提权启动失败: %v", callErr)
	}
	return nil
}

func resolveServiceTokenPath() string {
	if pd := strings.TrimSpace(os.Getenv("ProgramData")); pd != "" {
		return filepath.Join(pd, "PlumeDesk", "host.token")
	}
	return filepath.Join(os.Getenv("LOCALAPPDATA"), "PlumeDesk", "host.token")
}

func (m *hostManager) InstallService(serverURL, hostToken, deviceName string, insecure bool) (string, error) {
	if err := rejectControlChars(serverURL); err != nil {
		return "", err
	}
	if err := rejectControlChars(deviceName); err != nil {
		return "", err
	}
	hostExe, err := findHostExe()
	if err != nil {
		return "", err
	}
	// Stop user-mode local host first to avoid duplicate agents competing for capture/signaling.
	_, _ = m.Stop()

	tokFile := resolveServiceTokenPath()
	if err := os.MkdirAll(filepath.Dir(tokFile), 0700); err != nil {
		return "", err
	}
	if err := os.WriteFile(tokFile, []byte(hostToken), 0600); err != nil {
		return "", err
	}
	wsURL := toWSURL(serverURL)
	parts := []string{
		"install",
		"-server", syscall.EscapeArg(wsURL),
		"-password-file", syscall.EscapeArg(tokFile),
	}
	if dn := strings.TrimSpace(deviceName); dn != "" {
		parts = append(parts, "-name", syscall.EscapeArg(dn))
	}
	if insecure {
		parts = append(parts, "-insecure")
	}
	if err := shellExecuteRunAsWait(hostExe, strings.Join(parts, " ")); err != nil {
		return "", err
	}
	m.emitStatus()
	return "PlumeDeskHost 系统服务已安装并启动", nil
}

func (m *hostManager) UninstallService() (string, error) {
	hostExe, err := findHostExe()
	if err != nil {
		return "", err
	}
	if err := shellExecuteRunAsWait(hostExe, "uninstall"); err != nil {
		return "", err
	}
	_ = os.Remove(resolveServiceTokenPath())
	if la := strings.TrimSpace(os.Getenv("LOCALAPPDATA")); la != "" {
		_ = os.Remove(filepath.Join(la, "PlumeDesk", "host.token"))
	}
	m.emitStatus()
	return "PlumeDeskHost 系统服务已卸载", nil
}
