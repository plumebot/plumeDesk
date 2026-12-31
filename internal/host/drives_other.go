//go:build !windows

package host

func listPlatformDrives() []string {
	return nil
}
