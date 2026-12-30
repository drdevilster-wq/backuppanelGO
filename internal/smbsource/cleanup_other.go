//go:build !linux

package smbsource

import (
	"context"
	"log/slog"
)

func cleanupStale(context.Context, string, string, *slog.Logger) error { return ErrUnsupported }
