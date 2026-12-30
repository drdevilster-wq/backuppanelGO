//go:build !linux

package mount

import (
	"context"
	"errors"

	"github.com/drdevilster-wq/backuppanelGO/internal/disks"
	"github.com/drdevilster-wq/backuppanelGO/internal/target"
)

// hostSystem refuses every operation on every system but Linux: the
// operations depend on mount(2), umount(2) and Linux descriptors and cannot
// be made safe elsewhere.
func hostSystem() system { return unsupportedSystem{} }

type unsupportedSystem struct{}

func (unsupportedSystem) supported() error { return ErrUnsupported }

func (unsupportedSystem) listDisks(context.Context) (disks.Result, error) {
	return disks.Result{}, ErrUnsupported
}

func (unsupportedSystem) readState(string, string) (target.State, error) {
	return target.State{}, ErrUnsupported
}

func (unsupportedSystem) inspect(string) (string, error)     { return "", ErrUnsupported }
func (unsupportedSystem) device(string) (string, error)      { return "", ErrUnsupported }
func (unsupportedSystem) makeDirectory(string, string) error { return ErrUnsupported }
func (unsupportedSystem) bind(string) (bound, error)         { return nil, ErrUnsupported }
func (unsupportedSystem) mount(string, bound, string) error  { return ErrUnsupported }
func (unsupportedSystem) unmount(string) error               { return ErrUnsupported }

var _ system = unsupportedSystem{}
var _ = errors.Is
