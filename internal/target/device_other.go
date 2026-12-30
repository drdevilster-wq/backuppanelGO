//go:build !linux

package target

import "errors"

// deviceID is unavailable off Linux; Check needs the Linux host anyway.
func deviceID(string) (string, error) {
	return "", errors.New("device numbers are available on Linux only")
}
