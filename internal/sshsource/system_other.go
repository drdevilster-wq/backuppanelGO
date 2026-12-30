//go:build !linux

package sshsource

import (
	"context"
	"time"
)

// hostSystem refuses every check on every system but Linux: sshpass needs
// a descriptor the utility inherits and a pseudo-terminal, which os/exec
// does not hand down elsewhere.
func hostSystem(Options) (system, error) { return unsupportedSystem{}, nil }

type unsupportedSystem struct{}

func (unsupportedSystem) supported() error { return ErrUnsupported }

func (unsupportedSystem) scan(context.Context, string, int, time.Duration) (utilityOutput, error) {
	return utilityOutput{}, ErrUnsupported
}

func (unsupportedSystem) connect(context.Context, connectRequest) (utilityOutput, error) {
	return utilityOutput{}, ErrUnsupported
}

var _ system = unsupportedSystem{}
