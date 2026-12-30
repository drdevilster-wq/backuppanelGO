//go:build !linux

package smbsource

import "context"

// hostSystem refuses every mount on every system but Linux: the mount
// depends on mount.cifs, umount(2) and descriptors opened without
// following a symbolic link, and cannot be made safe elsewhere.
func hostSystem(Options) (system, error) { return unsupportedSystem{}, nil }

type unsupportedSystem struct{}

func (unsupportedSystem) supported() error { return ErrUnsupported }

func (unsupportedSystem) helper(string) (string, error) { return "", ErrUnsupported }

func (unsupportedSystem) openBase(string) (bound, error) { return nil, ErrUnsupported }

func (unsupportedSystem) readMounts(string) ([]mountEntry, error) {
	return nil, ErrUnsupported
}

func (unsupportedSystem) unmount(string) error { return ErrUnsupported }

func (unsupportedSystem) run(context.Context, string, []string, []string) (utilityOutput, error) {
	return utilityOutput{}, ErrUnsupported
}

var _ system = unsupportedSystem{}
