//go:build linux

package target

import (
	"fmt"
	"os"
	"syscall"
)

// devID is the device a file lives on, as "major:minor".
type devID struct{ major, minor uint64 }

func (d devID) String() string {
	return fmt.Sprintf("%d:%d", d.major, d.minor)
}

// splitDevID turns the "major:minor" of mountinfo into a devID.
func splitDevID(text string) (devID, bool) {
	var major, minor uint64
	if _, err := fmt.Sscanf(text, "%d:%d", &major, &minor); err != nil || fmt.Sprintf("%d:%d", major, minor) != text {
		return devID{}, false
	}
	return devID{major, minor}, true
}

// statDevice returns the device of the directory itself: lstat, so a symbolic
// link is not followed. It is what the process really sees at that name.
func statDevice(name string) (devID, error) {
	info, err := os.Lstat(name)
	if err != nil {
		return devID{}, err
	}
	status, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return devID{}, fmt.Errorf("no device number for %s", name)
	}
	return devID{deviceMajor(uint64(status.Dev)), deviceMinor(uint64(status.Dev))}, nil
}
