package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"
)

// The installation directory must be trusted. Avoid following a substituted
// symlink or waiting on a FIFO where the private file should be.
func readPrivate(path string) ([]byte, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	st := info.Sys().(*syscall.Stat_t)
	if info.Mode() != 0600 || int(st.Uid) != os.Geteuid() || st.Nlink != 1 {
		return nil, errors.New("config.json must be a private regular file owned by the service user with mode 0600 and one link")
	}
	return io.ReadAll(f)
}

// publish reports whether the new file is already visible, even when the
// final directory sync fails. Directory locking coordinates cooperating writers.
func publish(path string, old, data []byte) (bool, error) {
	dir := filepath.Dir(path)
	d, err := os.Open(dir)
	if err != nil {
		return false, err
	}
	defer d.Close()
	if err := syscall.Flock(int(d.Fd()), syscall.LOCK_EX); err != nil {
		return false, err
	}
	tmp, err := os.CreateTemp(dir, ".config-*.tmp")
	if err != nil {
		return false, err
	}
	name := tmp.Name()
	defer func() {
		if name != "" {
			os.Remove(name)
		}
	}()
	if err = tmp.Chmod(0600); err == nil {
		_, err = tmp.Write(data)
	}
	if err == nil {
		err = tmp.Sync()
	}
	if e := tmp.Close(); err == nil {
		err = e
	}
	if err != nil {
		return false, fmt.Errorf("prepare config: %w", err)
	}
	if old == nil {
		// Link is atomic and refuses an existing destination, including a symlink.
		if err = os.Link(name, path); err != nil {
			return false, err
		}
		if err = os.Remove(name); err != nil {
			return true, err
		}
	} else {
		current, err := readPrivate(path)
		if err != nil {
			return false, errors.Join(ErrConflict, err)
		}
		if !bytes.Equal(current, old) {
			return false, ErrConflict
		}
		if err = os.Rename(name, path); err != nil {
			return false, err
		}
	}
	name = ""
	return true, d.Sync()
}
