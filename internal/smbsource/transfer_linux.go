package smbsource

import (
	"context"
	"os"
)

// WithDirectory pins the selected directory for both rsync passes.
func WithDirectory(ctx context.Context, src Source, path string, use func(*os.File) error) error {
	if err := ValidateDirectory(src, path); err != nil {
		return err
	}
	return With(ctx, src, func(ctx context.Context, root string) error {
		dir, err := openShareDirectory(ctx, root, path)
		if err != nil {
			return err
		}
		defer dir.Close()
		return use(dir)
	})
}
