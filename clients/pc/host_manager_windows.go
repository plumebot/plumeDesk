//go:build windows

package main

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"unsafe"
)

type hostManager struct {
	mu         sync.Mutex
	cmd        *exec.Cmd
	running    bool
	pid        int
	lastLog    string
	serverURL  string
	deviceName string
	lastErr    string
}

func newHostManager() *hostManager {
	return &hostManager{
		lastLog: "未启动本机被控",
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
				abs, _ := filepath.Abs(c)
				return abs, nil
			}
		}
	}
	if st, serr := os.Stat(`build\plume-host.exe`); serr == nil && !st.IsDir() {
		abs, _ := filepath.Abs(`build\plume-host.exe`)
		return abs, nil
	}
	return "", fmt.Errorf("未找到 plume-host.exe，请确保与 PlumeDesk.exe 位于同一目录")
}

func toWSURL(raw string) string {
	s := strings.TrimRight(strings.TrimSpace(raw), "/")
	if s == "" {
		return "ws://127.0.0.1:8443/ws"
	}
	if strings.HasPrefix(s, "ws://") || strings.HasPrefix(s, "wss://") {
		if strings.HasSuffix(s, "/ws") {
			return s
		}
		return s + "/ws"
	}
	if strings.HasPrefix(s, "https://") {
		return "wss://" + strings.TrimPrefix(s, "https://") + "/ws"
	}
	if strings.HasPrefix(s, "http://") {
		return "ws://" + strings.TrimPrefix(s, "http://") + "/ws"
	}
	return "ws://" + s + "/ws"
}

func isHostServiceInstalled() bool {
	cmd := exec.Command("sc.exe", "query", "PlumeDeskHost")
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	return cmd.Run() == nil
}

func (m *hostManager) Status() LocalHostStatus {
	m.mu.Lock()
	defer m.mu.Unlock()
	return LocalHostStatus{
		Running:          m.running,
		ServiceInstalled: isHostServiceInstalled(),
		PID:              m.pid,
		LastLog:          m.lastLog,
		ServerURL:        m.serverURL,
		DeviceName:       m.deviceName,
		Error:            m.lastErr,
	}
}

func (m *hostManager) Start(serverURL, hostToken, deviceName string, insecure bool) (LocalHostStatus, error) {
	m.mu.Lock()
	if m.running && m.cmd != nil && m.cmd.Process != nil {
		st := LocalHostStatus{
			Running:          true,
			ServiceInstalled: isHostServiceInstalled(),
			PID:              m.pid,
			LastLog:          m.lastLog,
			ServerURL:        m.serverURL,
			DeviceName:       m.deviceName,
		}
		m.mu.Unlock()
		return st, nil
	}
	m.mu.Unlock()

	hostExe, err := findHostExe()
	if err != nil {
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
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	cmd.Env = append(os.Environ(), "PLUME_PASSWORD="+hostToken)

	stdout, _ := cmd.StdoutPipe()
	stderr, _ := cmd.StderrPipe()

	if err := cmd.Start(); err != nil {
		m.mu.Lock()
		m.lastErr = err.Error()
		m.lastLog = "启动失败: " + err.Error()
		m.mu.Unlock()
		return m.Status(), err
	}

	m.mu.Lock()
	m.cmd = cmd
	m.running = true
	m.pid = cmd.Process.Pid
	m.serverURL = wsURL
	m.deviceName = deviceName
	m.lastErr = ""
	m.lastLog = fmt.Sprintf("被控进程已启动 (PID %d) → %s", cmd.Process.Pid, wsURL)
	m.mu.Unlock()

	readLog := func(r io.Reader) {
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
			m.lastLog = line
			m.mu.Unlock()
		}
	}
	go readLog(stdout)
	go readLog(stderr)

	go func() {
		werr := cmd.Wait()
		m.mu.Lock()
		if m.cmd == cmd {
			m.cmd = nil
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
	}()

	return m.Status(), nil
}

func (m *hostManager) Stop() (LocalHostStatus, error) {
	m.mu.Lock()
	cmd := m.cmd
	m.cmd = nil
	m.running = false
	m.pid = 0
	m.lastLog = "被控进程已停止"
	m.mu.Unlock()

	if cmd != nil && cmd.Process != nil {
		_ = cmd.Process.Kill()
	}
	return m.Status(), nil
}

var (
	modShell32        = syscall.NewLazyDLL("shell32.dll")
	procShellExecuteW = modShell32.NewProc("ShellExecuteW")
)

func shellExecuteRunAs(exe, params string) error {
	verb, _ := syscall.UTF16PtrFromString("runas")
	file, _ := syscall.UTF16PtrFromString(exe)
	args, _ := syscall.UTF16PtrFromString(params)
	dir, _ := syscall.UTF16PtrFromString(filepath.Dir(exe))
	r, _, _ := procShellExecuteW.Call(
		0,
		uintptr(unsafe.Pointer(verb)),
		uintptr(unsafe.Pointer(file)),
		uintptr(unsafe.Pointer(args)),
		uintptr(unsafe.Pointer(dir)),
		1, // SW_SHOWNORMAL
	)
	if r <= 32 {
		return fmt.Errorf("UAC 提权启动失败 (code=%d)", r)
	}
	return nil
}

func (m *hostManager) InstallService(serverURL, hostToken, deviceName string, insecure bool) (string, error) {
	hostExe, err := findHostExe()
	if err != nil {
		return "", err
	}
	cfgDir := filepath.Join(os.Getenv("LOCALAPPDATA"), "PlumeDesk")
	if err := os.MkdirAll(cfgDir, 0700); err != nil {
		return "", err
	}
	tokFile := filepath.Join(cfgDir, "host.token")
	if err := os.WriteFile(tokFile, []byte(hostToken), 0600); err != nil {
		return "", err
	}
	wsURL := toWSURL(serverURL)
	parts := []string{
		"install",
		"-server", fmt.Sprintf(`"%s"`, wsURL),
		"-password-file", fmt.Sprintf(`"%s"`, tokFile),
	}
	if strings.TrimSpace(deviceName) != "" {
		parts = append(parts, "-name", fmt.Sprintf(`"%s"`, strings.TrimSpace(deviceName)))
	}
	if insecure {
		parts = append(parts, "-insecure")
	}
	if err := shellExecuteRunAs(hostExe, strings.Join(parts, " ")); err != nil {
		return "", err
	}
	return "已发起 UAC 提权安装 PlumeDeskHost 系统服务", nil
}

func (m *hostManager) UninstallService() (string, error) {
	hostExe, err := findHostExe()
	if err != nil {
		return "", err
	}
	if err := shellExecuteRunAs(hostExe, "uninstall"); err != nil {
		return "", err
	}
	return "已发起 UAC 提权卸载 PlumeDeskHost 系统服务", nil
}
