//go:build linux

package target

import (
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"syscall"
)

// linuxProbe is the operating-system layer of the write test on Linux.
type linuxProbe struct{}

// hostProbe is the Linux operating-system layer of the write test.
func hostProbe() probeOS { return linuxProbe{} }

func (linuxProbe) supported() error { return nil }

// oTmpfile is O_TMPFILE of the Linux ABI, 0x410000 on every Linux platform
// the Go standard library lists. The standard library does not export it for
// amd64. Together with O_EXCL it makes an unnamed file that the kernel
// removes when its last descriptor closes.
const oTmpfile = 0x410000

// atFdcwd is AT_FDCWD of the Linux ABI (-100).
const atFdcwd = -100

// directoryFlags opens a directory without following a symbolic link and
// without leaking the descriptor into other programs.
const directoryFlags = syscall.O_RDONLY | syscall.O_DIRECTORY | syscall.O_NOFOLLOW | syscall.O_CLOEXEC

func (linuxProbe) random(buf []byte) error {
	_, err := io.ReadFull(rand.Reader, buf)
	return err
}

// openDirectory opens every component of the path from the root downwards,
// each with O_NOFOLLOW, and keeps the descriptor of the last one. A symbolic
// link anywhere on the way, including the last component, is refused.
func (linuxProbe) openDirectory(path string) (probeDirectory, error) {
	fd, err := openChain(path)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	return &linuxDirectory{fd: fd, path: path}, nil
}

// openChain walks the absolute path component by component. Each step opens
// the next name relative to the descriptor of the previous component, so a
// directory that was replaced after an earlier step is not what gets opened.
func openChain(path string) (int, error) {
	if !strings.HasPrefix(path, "/") {
		return -1, syscall.EINVAL
	}
	fd, err := openat(atFdcwd, "/", directoryFlags, 0)
	if err != nil {
		return -1, err
	}
	for _, component := range strings.Split(strings.Trim(path, "/"), "/") {
		if component == "" || component == "." || component == ".." {
			syscall.Close(fd)
			return -1, syscall.EINVAL
		}
		next, err := openat(fd, component, directoryFlags, 0)
		syscall.Close(fd)
		if err != nil {
			return -1, err
		}
		fd = next
	}
	return fd, nil
}

type linuxDirectory struct {
	fd   int
	path string
}

func (d *linuxDirectory) identity() (devID, uint64, error) {
	var st syscall.Stat_t
	if err := syscall.Fstat(d.fd, &st); err != nil {
		return devID{}, 0, err
	}
	return devID{deviceMajor(st.Dev), deviceMinor(st.Dev)}, st.Ino, nil
}

// freeBytes is what unprivileged users may still write: statfs(2) Bavail.
func (d *linuxDirectory) freeBytes() (uint64, error) {
	var fs syscall.Statfs_t
	if err := syscall.Fstatfs(d.fd, &fs); err != nil {
		return 0, err
	}
	return fs.Bavail * uint64(fs.Bsize), nil
}

// createTemporary makes the unnamed probe file inside the bound directory.
// There is no other way: a filesystem without O_TMPFILE gets a refusal, not
// a named file, because a named one could be swapped and removed by mistake.
func (d *linuxDirectory) createTemporary() (probeFile, error) {
	fd, err := openat(d.fd, ".", syscall.O_RDWR|oTmpfile|syscall.O_EXCL|syscall.O_CLOEXEC, 0o600)
	if err != nil {
		if errors.Is(err, syscall.EOPNOTSUPP) || errors.Is(err, syscall.EINVAL) || errors.Is(err, syscall.EISDIR) {
			return nil, fmt.Errorf("%w: %s does not support O_TMPFILE", ErrUnsupported, d.path)
		}
		return nil, err
	}
	var st syscall.Stat_t
	if err := syscall.Fstat(fd, &st); err != nil {
		syscall.Close(fd)
		return nil, err
	}
	if st.Mode&0o777 != 0o600 {
		// The umask can only narrow the mode; a mounted filesystem with
		// other defaults could widen it, and the probe data must stay private.
		if err := syscall.Fchmod(fd, 0o600); err != nil {
			syscall.Close(fd)
			return nil, err
		}
	}
	return &linuxFile{fd: fd}, nil
}

// stillName opens the name again, component by component without following
// symbolic links, and compares it with the bound directory by device and
// inode.
func (d *linuxDirectory) stillName(name string) (bool, error) {
	fd, err := openChain(name)
	if err != nil {
		return false, &os.PathError{Op: "open", Path: name, Err: err}
	}
	defer syscall.Close(fd)
	var st syscall.Stat_t
	if err := syscall.Fstat(fd, &st); err != nil {
		return false, err
	}
	own, inode, err := d.identity()
	if err != nil {
		return false, err
	}
	return own.String() == devID{deviceMajor(st.Dev), deviceMinor(st.Dev)}.String() && inode == st.Ino, nil
}

func (d *linuxDirectory) close() error {
	if d.fd < 0 {
		return nil
	}
	err := syscall.Close(d.fd)
	d.fd = -1
	return err
}

// openat is openat(2) with a retry on EINTR.
func openat(dirfd int, name string, flags int, mode uint32) (int, error) {
	for {
		fd, err := syscall.Openat(dirfd, name, flags, mode)
		if errors.Is(err, syscall.EINTR) {
			continue
		}
		return fd, err
	}
}

// linuxFile is the unnamed temporary file. It is removed by the kernel when
// its only descriptor is closed.
type linuxFile struct {
	fd int
}

func (f *linuxFile) writeAll(data []byte) error {
	for len(data) > 0 {
		n, err := syscall.Write(f.fd, data)
		if errors.Is(err, syscall.EINTR) {
			continue
		}
		if err != nil {
			return err
		}
		if n == 0 {
			return io.ErrShortWrite
		}
		data = data[n:]
	}
	return nil
}

func (f *linuxFile) sync() error {
	for {
		err := syscall.Fdatasync(f.fd)
		if errors.Is(err, syscall.EINTR) {
			continue
		}
		return err
	}
}

// readBack reads the file from its start through the same descriptor: an
// unnamed file cannot be opened a second time.
func (f *linuxFile) readBack(size int) ([]byte, error) {
	got := make([]byte, size)
	if _, err := syscall.Seek(f.fd, 0, io.SeekStart); err != nil {
		return nil, err
	}
	for at := 0; at < size; {
		n, err := syscall.Read(f.fd, got[at:])
		if errors.Is(err, syscall.EINTR) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if n == 0 {
			return nil, io.ErrUnexpectedEOF
		}
		at += n
	}
	return got, nil
}

func (f *linuxFile) close() error {
	if f.fd < 0 {
		return nil
	}
	err := syscall.Close(f.fd)
	f.fd = -1
	return err
}

var (
	_ probeOS        = linuxProbe{}
	_ probeDirectory = (*linuxDirectory)(nil)
	_ probeFile      = (*linuxFile)(nil)
)
