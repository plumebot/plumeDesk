//go:build windows

package host

import (
	"fmt"
	"net"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	ewxShutdown    = 0x00000001
	ewxReboot      = 0x00000002
	ewxPowerOff    = 0x00000008
	ewxForceIfHung = 0x00000010
)

var (
	modPowrProf         = windows.NewLazySystemDLL("powrprof.dll")
	procSetSuspendState = modPowrProf.NewProc("SetSuspendState")
	procLockWorkStation = user32.NewProc("LockWorkStation")
	procExitWindowsEx   = user32.NewProc("ExitWindowsEx")
)

// ExecutePowerAction performs a controlled Windows power operation.
// Supported actions: "lock", "sleep", "restart", "shutdown".
func ExecutePowerAction(action string) error {
	switch strings.ToLower(strings.TrimSpace(action)) {
	case "lock":
		r, _, err := procLockWorkStation.Call()
		if r == 0 {
			return fmt.Errorf("LockWorkStation failed: %w", err)
		}
		return nil

	case "sleep":
		_ = enableShutdownPrivilege()
		r, _, err := procSetSuspendState.Call(0, 0, 0)
		if r == 0 {
			return fmt.Errorf("SetSuspendState failed: %w", err)
		}
		return nil

	case "restart":
		if err := enableShutdownPrivilege(); err != nil {
			return err
		}
		r, _, err := procExitWindowsEx.Call(ewxReboot|ewxForceIfHung, 0)
		if r == 0 {
			return fmt.Errorf("ExitWindowsEx(reboot) failed: %w", err)
		}
		return nil

	case "shutdown":
		if err := enableShutdownPrivilege(); err != nil {
			return err
		}
		r, _, err := procExitWindowsEx.Call(ewxShutdown|ewxPowerOff|ewxForceIfHung, 0)
		if r == 0 {
			return fmt.Errorf("ExitWindowsEx(shutdown) failed: %w", err)
		}
		return nil

	default:
		return fmt.Errorf("unsupported power action: %q", action)
	}
}

func enableShutdownPrivilege() error {
	var token windows.Token
	if err := windows.OpenProcessToken(windows.CurrentProcess(), windows.TOKEN_ADJUST_PRIVILEGES|windows.TOKEN_QUERY, &token); err != nil {
		return fmt.Errorf("OpenProcessToken: %w", err)
	}
	defer token.Close()

	privName, err := windows.UTF16PtrFromString("SeShutdownPrivilege")
	if err != nil {
		return err
	}
	var luid windows.LUID
	if err := windows.LookupPrivilegeValue(nil, privName, &luid); err != nil {
		return fmt.Errorf("LookupPrivilegeValue: %w", err)
	}

	tp := windows.Tokenprivileges{
		PrivilegeCount: 1,
		Privileges: [1]windows.LUIDAndAttributes{
			{
				Luid:       luid,
				Attributes: windows.SE_PRIVILEGE_ENABLED,
			},
		},
	}
	if err := windows.AdjustTokenPrivileges(token, false, &tp, uint32(unsafe.Sizeof(tp)), nil, nil); err != nil {
		return fmt.Errorf("AdjustTokenPrivileges: %w", err)
	}
	return nil
}

// DetectPrimaryMAC returns the uppercase colon-separated MAC address of the primary active IPv4 NIC.
func DetectPrimaryMAC() string {
	ifaces, err := net.Interfaces()
	if err != nil {
		return ""
	}
	fallback := ""
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		if len(iface.HardwareAddr) != 6 {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil || len(addrs) == 0 {
			continue
		}
		hasIPv4 := false
		for _, a := range addrs {
			if ipNet, ok := a.(*net.IPNet); ok && ipNet.IP.To4() != nil && !ipNet.IP.IsLoopback() && !ipNet.IP.IsLinkLocalUnicast() {
				hasIPv4 = true
				break
			}
		}
		if !hasIPv4 {
			continue
		}
		mac := strings.ToUpper(iface.HardwareAddr.String())
		lname := strings.ToLower(iface.Name)
		isVirtual := strings.Contains(lname, "virtual") || strings.Contains(lname, "vmware") ||
			strings.Contains(lname, "veth") || strings.Contains(lname, "hyper-v") ||
			strings.Contains(lname, "loopback") || strings.Contains(lname, "tap") ||
			strings.Contains(lname, "tun") || strings.Contains(lname, "clash") ||
			strings.Contains(lname, "wintun")
		if !isVirtual {
			return mac
		}
		if fallback == "" {
			fallback = mac
		}
	}
	return fallback
}
