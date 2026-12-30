//go:build linux

package smbsource

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"strings"
	"syscall"
)

func readShareDirectory(ctx context.Context, root, subdir string) (bool, error) {
	file, err := openShareDirectory(ctx, root, subdir)
	if err != nil {
		return false, err
	}
	defer file.Close()
	names, err := file.Readdirnames(1)
	if ctx.Err() != nil {
		return false, ctx.Err()
	}
	if err != nil && err != io.EOF {
		return false, dirStepError(file.Name(), err)
	}
	return len(names) == 0, nil
}

// Both checks and previews open the validated path component by component
// without following links. The caller closes the file before unmounting.
func openShareDirectory(ctx context.Context, root, subdir string) (*os.File, error) {
	fd, err := openChain(root)
	if err != nil {
		return nil, dirStepError(root, err)
	}
	dir := &linuxDir{fd: fd, path: root}
	defer func() { dir.close() }()
	if subdir != "" {
		for _, component := range strings.Split(subdir, "/") {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			next, err := dir.child(component)
			if err != nil {
				return nil, dirStepError(dir.path+"/"+component, err)
			}
			dir.close()
			dir = next
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	file := os.NewFile(uintptr(dir.fd), dir.path)
	dir.fd = -1 // file now owns the final descriptor
	return file, nil
}

func dirStepError(path string, err error) error {
	switch {
	case errors.Is(err, syscall.ENOENT):
		return &fs.PathError{Op: "openat", Path: path, Err: fs.ErrNotExist}
	case errors.Is(err, syscall.ENOTDIR), errors.Is(err, syscall.ELOOP):
		return &fs.PathError{Op: "openat", Path: path, Err: errDirNotDirectory}
	case errors.Is(err, syscall.EACCES), errors.Is(err, syscall.EPERM):
		return &fs.PathError{Op: "openat", Path: path, Err: errDirDenied}
	}
	return err
}

// openChain opens every component of an absolute path from the root
// downwards with O_NOFOLLOW and makes nothing: the walk looks at what is
// there, and a name that vanished is an error. A symbolic link anywhere in
// the path is refused.
func openChain(path string) (int, error) {
	if !strings.HasPrefix(path, "/") {
		return -1, &fs.PathError{Op: "openat", Path: path, Err: syscall.EINVAL}
	}
	fd, err := openat(atFdcwd, "/", directoryFlags, 0)
	if err != nil {
		return -1, &fs.PathError{Op: "openat", Path: "/", Err: err}
	}
	parts := strings.Split(strings.Trim(path, "/"), "/")
	if len(parts) == 1 && parts[0] == "" {
		parts = nil // "/" names the root and nothing below it
	}
	for i, component := range parts {
		if component == "" || component == "." || component == ".." {
			syscall.Close(fd)
			return -1, &fs.PathError{Op: "openat", Path: path, Err: syscall.EINVAL}
		}
		prefix := "/" + strings.Join(parts[:i+1], "/")
		next, err := openat(fd, component, directoryFlags, 0)
		if err != nil {
			why := err
			if errors.Is(err, syscall.ENOTDIR) && componentKind(fd, component) == "link" {
				why = syscall.ELOOP
			}
			syscall.Close(fd)
			return -1, &fs.PathError{Op: "openat", Path: prefix, Err: why}
		}
		syscall.Close(fd)
		fd = next
	}
	return fd, nil
}

func previewShare(ctx context.Context, root, subdir string) ([]Entry, error) {
	file, err := openShareDirectory(ctx, root, subdir)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	entries, err := readPreview(file)
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err != nil {
		return nil, dirStepError(file.Name(), err)
	}
	return entries, nil
}
