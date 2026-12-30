package smbsource

import (
	"context"
	"errors"
	"log/slog"
)

// CleanupStale runs once before the service accepts operations. Each
// warning is local to one leftover. A scan error stops the sweep.
func CleanupStale(ctx context.Context) error {
	if ctx == nil {
		return errors.New("smbsource: nil context")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	err := cleanupStale(ctx, DefaultBase, DefaultOptions().MountInfo, slog.Default())
	if err != nil {
		slog.Warn("SMB startup cleanup stopped", "error", err)
	}
	return err
}
