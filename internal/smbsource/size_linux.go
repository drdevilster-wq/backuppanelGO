package smbsource

import (
	"context"
	"errors"
	"io"
	"os"
	"syscall"

	"github.com/drdevilster-wq/backuppanelGO/internal/usage"
)

func Measure(ctx context.Context, src Source, path string) (usage.Totals, error) {
	if err := ValidateDirectory(src, path); err != nil {
		return usage.Totals{}, err
	}
	var total usage.Totals
	err := With(ctx, src, func(ctx context.Context, root string) error {
		dir, err := openShareDirectory(ctx, root, path)
		if err != nil {
			return err
		}
		defer dir.Close()
		return countDirectory(ctx, dir, &total)
	})
	if err != nil {
		return usage.Totals{}, err
	}
	return total, nil
}

func countDirectory(ctx context.Context, dir *os.File, total *usage.Totals) error {
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		names, err := dir.Readdirnames(128)
		if err == io.EOF {
			return ctx.Err()
		}
		if err != nil {
			return err
		}
		for _, name := range names {
			if err := ctx.Err(); err != nil {
				return err
			}
			if err := countEntry(ctx, dir, name, total); err != nil {
				return err
			}
		}
	}
}

func countEntry(ctx context.Context, dir *os.File, name string, total *usage.Totals) error {
	const oPath = 0x200000 // Linux O_PATH: inspect metadata without opening FIFOs or devices for reading.
	fd, err := openat(int(dir.Fd()), name, oPath|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer syscall.Close(fd)
	var st syscall.Stat_t
	if err = syscall.Fstat(fd, &st); err != nil {
		return err
	}
	switch st.Mode & syscall.S_IFMT {
	case syscall.S_IFREG:
		if st.Size < 0 || ^uint64(0)-total.Bytes < uint64(st.Size) {
			return errors.New("size overflow")
		}
		total.Files++
		total.Bytes += uint64(st.Size)
	case syscall.S_IFDIR:
		child, err := openat(fd, ".", directoryFlags, 0)
		if err != nil {
			return err
		}
		sub := os.NewFile(uintptr(child), name)
		defer sub.Close()
		total.Directories++
		return countDirectory(ctx, sub, total)
	}
	return nil
}
