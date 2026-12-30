package web

import (
	"errors"
	"os"
	"syscall"
)

func openLog(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR|os.O_APPEND|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0600)
	if err != nil {
		return nil, err
	}
	info, err := f.Stat()
	if err == nil {
		st := info.Sys().(*syscall.Stat_t)
		if info.Mode() != 0600 || int(st.Uid) != os.Geteuid() || st.Nlink != 1 {
			err = errors.New("expected a private regular log file")
		}
	}
	if err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}
