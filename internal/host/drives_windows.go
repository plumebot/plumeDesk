//go:build windows

package host

import (
	"fmt"

	"golang.org/x/sys/windows"
)

func listPlatformDrives() []string {
	mask, err := windows.GetLogicalDrives()
	if err != nil {
		return nil
	}
	var drives []string
	for i := 0; i < 26; i++ {
		if mask&(1<<uint(i)) == 0 {
			continue
		}
		root := fmt.Sprintf("%c:\\", 'A'+i)
		p, err := windows.UTF16PtrFromString(root)
		if err != nil {
			continue
		}
		// Skip disconnected remote drives and empty optical drives so listing never stalls.
		dt := windows.GetDriveType(p)
		if dt == windows.DRIVE_FIXED || dt == windows.DRIVE_REMOVABLE || dt == windows.DRIVE_RAMDISK {
			drives = append(drives, root)
		}
	}
	return drives
}
