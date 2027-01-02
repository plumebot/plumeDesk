//go:build windows

package main

import (
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/sys/windows/registry"
	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/mgr"
	"plumedesk/internal/host"
)

const (
	serviceName          = "PlumeDeskHost"
	maxServiceLogBytes   = 2 << 20 // 2 MiB
)

func initRoleFileLog(fileName, tempFileName string) {
	candidates := []string{}
	if pd := strings.TrimSpace(os.Getenv("ProgramData")); pd != "" {
		candidates = append(candidates, filepath.Join(pd, "PlumeDesk", fileName))
	}
	candidates = append(candidates, filepath.Join(os.TempDir(), tempFileName))

	for _, p := range candidates {
		if err := os.MkdirAll(filepath.Dir(p), 0700); err != nil {
			continue
		}
		flags := os.O_CREATE | os.O_WRONLY | os.O_APPEND
		if fi, err := os.Stat(p); err == nil && fi.Size() > maxServiceLogBytes {
			flags = os.O_CREATE | os.O_WRONLY | os.O_TRUNC
		}
		f, err := os.OpenFile(p, flags, 0600)
		if err == nil {
			log.SetOutput(f)
			return
		}
	}
}

func initServiceFileLog() {
	initRoleFileLog("host-service.log", "PlumeDesk-host-service.log")
}

func initWorkerFileLog() {
	initRoleFileLog("host-worker.log", "PlumeDesk-host-worker.log")
}

type plumeService struct {
	exePath string
	args    []string
}

func (s *plumeService) Execute(svcArgs []string, req <-chan svc.ChangeRequest, status chan<- svc.Status) (bool, uint32) {
	const accepted = svc.AcceptStop | svc.AcceptShutdown | svc.AcceptSessionChange
	status <- svc.Status{State: svc.StartPending}

	stopCh := make(chan struct{})
	doneCh := make(chan struct{})
	sessionCh := make(chan struct{}, 4)
	sup := host.NewSessionSupervisor(s.exePath, s.args)
	go func() {
		defer close(doneCh)
		sup.Run(stopCh, sessionCh)
	}()

	status <- svc.Status{State: svc.Running, Accepts: accepted}

	for r := range req {
		switch r.Cmd {
		case svc.Interrogate:
			status <- r.CurrentStatus
		case svc.SessionChange:
			select {
			case sessionCh <- struct{}{}:
			default:
			}
		case svc.Stop, svc.Shutdown:
			status <- svc.Status{State: svc.StopPending}
			close(stopCh)
			select {
			case <-doneCh:
			case <-time.After(5 * time.Second):
			}
			return false, 0
		}
	}
	close(stopCh)
	<-doneCh
	return false, 0
}

func installService(extraArgs []string) error {
	exePath, err := os.Executable()
	if err != nil {
		return err
	}
	exePath, err = filepath.Abs(exePath)
	if err != nil {
		return err
	}

	m, err := mgr.Connect()
	if err != nil {
		return fmt.Errorf("连接服务管理器失败（请以管理员权限运行）: %w", err)
	}
	defer m.Disconnect()

	if existing, err := m.OpenService(serviceName); err == nil {
		log.Printf("[service] 检测到已有服务 %s，正在停止并重新安装...", serviceName)
		_, _ = existing.Control(svc.Stop)
		stopDeadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(stopDeadline) {
			st, qerr := existing.Query()
			if qerr != nil || st.State == svc.Stopped {
				break
			}
			time.Sleep(250 * time.Millisecond)
		}
		if derr := existing.Delete(); derr != nil {
			existing.Close()
			return fmt.Errorf("删除旧服务 %s 失败: %w", serviceName, derr)
		}
		existing.Close()

		goneDeadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(goneDeadline) {
			probe, perr := m.OpenService(serviceName)
			if perr != nil {
				break
			}
			probe.Close()
			time.Sleep(250 * time.Millisecond)
		}
	}

	for _, a := range extraArgs {
		low := strings.ToLower(strings.TrimSpace(a))
		if low == "-password" || low == "--password" || strings.HasPrefix(low, "-password=") || strings.HasPrefix(low, "--password=") {
			log.Printf("[service] WARNING: 检测到命令行明文 -password 参数，多用户主机建议改用 -password-file（并设置仅 SYSTEM/Administrators 可读 ACL）")
			break
		}
	}

	svcArgs := append([]string{"service"}, extraArgs...)
	cfg := mgr.Config{
		StartType:   mgr.StartAutomatic,
		DisplayName: "PlumeDesk Remote Host",
		Description: "PlumeDesk 无人值守远程控制被控端守护服务",
	}
	s, err := m.CreateService(serviceName, exePath, cfg, svcArgs...)
	if err != nil {
		return fmt.Errorf("创建服务失败: %w", err)
	}
	defer s.Close()

	_ = s.SetRecoveryActions([]mgr.RecoveryAction{
		{Type: mgr.ServiceRestart, Delay: 5 * time.Second},
		{Type: mgr.ServiceRestart, Delay: 10 * time.Second},
		{Type: mgr.ServiceRestart, Delay: 30 * time.Second},
	}, 86400)

	_ = ensureSoftwareSASPolicy()

	if err := s.Start(); err != nil {
		return fmt.Errorf("服务已安装但启动失败: %w", err)
	}
	startDeadline := time.Now().Add(5 * time.Second)
	running := false
	for time.Now().Before(startDeadline) {
		st, qerr := s.Query()
		if qerr == nil && st.State == svc.Running {
			running = true
			break
		}
		time.Sleep(250 * time.Millisecond)
	}
	if !running {
		return fmt.Errorf("服务 %s 已安装但未能在 5 秒内进入运行状态", serviceName)
	}
	log.Printf("[service] 服务 %s 已启动", serviceName)

	log.Printf("[service] 已安装 Windows 服务 %s (%s)", serviceName, exePath)
	return nil
}

func ensureSoftwareSASPolicy() error {
	const keyPath = `SOFTWARE\Microsoft\Windows\CurrentVersion\Policies\System`
	k, err := registry.OpenKey(registry.LOCAL_MACHINE, keyPath, registry.QUERY_VALUE|registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer k.Close()
	val, _, err := k.GetIntegerValue("SoftwareSASGeneration")
	if err == nil && (val&1) != 0 {
		return nil
	}
	return k.SetDWordValue("SoftwareSASGeneration", uint32(val|1))
}

func uninstallService() error {
	m, err := mgr.Connect()
	if err != nil {
		return fmt.Errorf("连接服务管理器失败（请以管理员权限运行）: %w", err)
	}
	defer m.Disconnect()

	s, err := m.OpenService(serviceName)
	if err != nil {
		return fmt.Errorf("打开服务 %s 失败: %w", serviceName, err)
	}
	defer s.Close()

	_, _ = s.Control(svc.Stop)
	time.Sleep(500 * time.Millisecond)
	if err := s.Delete(); err != nil {
		return fmt.Errorf("删除服务失败: %w", err)
	}
	log.Printf("[service] 已卸载 Windows 服务 %s", serviceName)
	return nil
}

func startService() error {
	m, err := mgr.Connect()
	if err != nil {
		return fmt.Errorf("连接服务管理器失败（请以管理员权限运行）: %w", err)
	}
	defer m.Disconnect()

	s, err := m.OpenService(serviceName)
	if err != nil {
		return fmt.Errorf("打开服务 %s 失败: %w", serviceName, err)
	}
	defer s.Close()

	st, qerr := s.Query()
	if qerr == nil && st.State == svc.Running {
		return nil
	}
	if err := s.Start(); err != nil {
		return fmt.Errorf("启动服务 %s 失败: %w", serviceName, err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		st, qerr = s.Query()
		if qerr == nil && st.State == svc.Running {
			return nil
		}
		time.Sleep(250 * time.Millisecond)
	}
	return fmt.Errorf("服务 %s 未能在 5 秒内进入运行状态", serviceName)
}

func stopService() error {
	m, err := mgr.Connect()
	if err != nil {
		return fmt.Errorf("连接服务管理器失败（请以管理员权限运行）: %w", err)
	}
	defer m.Disconnect()

	s, err := m.OpenService(serviceName)
	if err != nil {
		return fmt.Errorf("打开服务 %s 失败: %w", serviceName, err)
	}
	defer s.Close()

	st, qerr := s.Query()
	if qerr == nil && st.State == svc.Stopped {
		return nil
	}
	if _, err := s.Control(svc.Stop); err != nil {
		return fmt.Errorf("停止服务 %s 失败: %w", serviceName, err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		st, qerr = s.Query()
		if qerr == nil && st.State == svc.Stopped {
			return nil
		}
		time.Sleep(250 * time.Millisecond)
	}
	return fmt.Errorf("服务 %s 未能在 5 秒内停止", serviceName)
}

func runWindowsService(extraArgs []string) error {
	initServiceFileLog()
	_ = ensureSoftwareSASPolicy()
	exePath, err := os.Executable()
	if err != nil {
		return err
	}
	return svc.Run(serviceName, &plumeService{exePath: exePath, args: extraArgs})
}
