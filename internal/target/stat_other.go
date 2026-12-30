//go:build !linux

package target

import (
	"errors"
	"fmt"
)

// devID is the device a file lives on, as "major:minor".
type devID struct{ major, minor uint64 }

func (d devID) String() string {
	return fmt.Sprintf("%d:%d", d.major, d.minor)
}

// statDevice is unavailable off Linux; Check needs the Linux host anyway.
func statDevice(string) (devID, error) {
	return devID{}, errors.New("device numbers are available on Linux only")
}
