//go:build linux

package target

import (
	"fmt"
	"os"
	"syscall"
)

// deviceID returns "major:minor" of the block device node: the device the
// target filesystem is supposed to live on.
func deviceID(partition string) (string, error) {
	info, err := os.Stat(partition)
	if err != nil {
		return "", err
	}
	mode := info.Mode()
	if mode&os.ModeDevice == 0 || mode&os.ModeCharDevice != 0 {
		return "", fmt.Errorf("%s is not a block device", partition)
	}
	status, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return "", fmt.Errorf("no device number for %s", partition)
	}
	return fmt.Sprintf("%d:%d", deviceMajor(uint64(status.Rdev)), deviceMinor(uint64(status.Rdev))), nil
}
