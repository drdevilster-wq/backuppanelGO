//go:build linux

package mount

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"
	"syscall"

	"github.com/drdevilster-wq/backuppanelGO/internal/disks"
	"github.com/drdevilster-wq/backuppanelGO/internal/target"
)

// hostSystem is the Linux operating-system layer.
func hostSystem() system { return linuxSystem{} }

type linuxSystem struct{}

func (linuxSystem) supported() error { return nil }

// listDisks is disks.List: fresh and read-only. It is also the only reader
// of fstab.
func (linuxSystem) listDisks(ctx context.Context) (disks.Result, error) {
	return disks.List(ctx)
}

func (linuxSystem) readState(mountInfo, pbsConfig string) (target.State, error) {
	return target.ReadState()
}

// inspect walks the path component by component with O_NOFOLLOW, so a
// symbolic link anywhere on the way is reported as "link", never followed.
func (linuxSystem) inspect(path string) (string, error) {
	fd, kind, err := openChain(path)
	if err != nil {
		if errors.Is(err, syscall.ENOENT) {
			return "", nil
		}
		return "", err
	}
	if fd >= 0 {
		syscall.Close(fd)
	}
	return kind, nil
}

func (linuxSystem) device(partition string) (string, error) {
	info, err := os.Stat(partition)
	if err != nil {
		return "", err
	}
	mode := info.Mode()
	if mode&os.ModeDevice == 0 || mode&os.ModeCharDevice != 0 {
		return "", fmt.Errorf("%s is not a block device", partition)
	}
	status, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return "", fmt.Errorf("no device number for %s", partition)
	}
	return devNumber(uint64(status.Rdev)), nil
}

func (linuxSystem) makeDirectory(mnt, name string) error {
	dir, err := openChainDir(mnt)
	if err != nil {
		return err
	}
	defer syscall.Close(dir)
	if err := syscall.Mkdirat(dir, name, 0o755); err != nil {
		return err
	}
	// What was made must be a directory and not a symbolic link.
	fd, kind, err := openChain(mnt + "/" + name)
	if err == nil && fd >= 0 {
		syscall.Close(fd)
	}
	if err != nil || kind != "dir" {
		return fmt.Errorf("%s was not created as a directory", mnt+"/"+name)
	}
	return nil
}

// bind opens the directory without following a symbolic link as its last
// component and keeps the descriptor. A symbolic link is ELOOP, a file is
// ENOTDIR: the two are told apart so that nothing is ever followed.
func (linuxSystem) bind(path string) (bound, error) {
	fd, kind, err := openChain(path)
	if err != nil {
		return nil, &fs.PathError{Op: "open", Path: path, Err: err}
	}
	switch kind {
	case "dir", "mount":
		return &linuxBound{fd: fd, dir: path}, nil
	case "link":
		return nil, &fs.PathError{Op: "open", Path: path, Err: syscall.ELOOP}
	default:
		syscall.Close(fd)
		return nil, &fs.PathError{Op: "open", Path: path, Err: syscall.ENOTDIR}
	}
}

// mount(2) flags of a backup disk; the standard library exports them.
const msFlags = syscall.MS_NOSUID | syscall.MS_NODEV | syscall.MS_NOEXEC

// umountNoFollow is UMOUNT_NOFOLLOW of the Linux ABI (0x8): do not follow a
// symbolic link as the target. The standard library does not export it.
const umountNoFollow = 0x8

func (linuxSystem) mount(partition string, target bound, options string) error {
	// The target is the descriptor itself, so the mount lands on the
	// directory that was opened, whatever its name points to by now. The
	// per-mount flags are passed as flags; ext4 needs no data string.
	return syscall.Mount(partition, target.path(), "ext4", msFlags, "")
}

func (linuxSystem) unmount(name string) error {
	// umount(2) by the validated absolute name: no MNT_FORCE, no
	// MNT_DETACH, and the last component is not followed should it have
	// become a symbolic link since it was checked.
	return syscall.Unmount(name, umountNoFollow)
}

type linuxBound struct {
	fd  int
	dir string
}

// path is /proc/self/fd/N: a name for the open descriptor itself.
func (b *linuxBound) path() string { return fmt.Sprintf("/proc/self/fd/%d", b.fd) }

// name is the absolute path the directory was opened by.
func (b *linuxBound) name() string { return b.dir }

func (b *linuxBound) entries() ([]string, error) {
	return readDirNames(b.fd)
}

// device is the device of the directory as the process sees it: fstat of
// the descriptor, so a symbolic link is never followed.
func (b *linuxBound) device() (string, error) {
	var st syscall.Stat_t
	if err := syscall.Fstat(b.fd, &st); err != nil {
		return "", err
	}
	return devNumber(uint64(st.Dev)), nil
}

func (b *linuxBound) close() error {
	if b.fd < 0 {
		return nil
	}
	err := syscall.Close(b.fd)
	b.fd = -1
	return err
}

const (
	directoryFlags = syscall.O_RDONLY | syscall.O_DIRECTORY | syscall.O_NOFOLLOW | syscall.O_CLOEXEC
	atFdcwd        = -100     // AT_FDCWD, not exported by syscall for Linux
	oPath          = 0x200000 // O_PATH on linux/amd64, not exported by syscall: opens any file without reading it
)

// openChainDir opens a directory component by component and returns its
// descriptor; a symbolic link anywhere is refused.
func openChainDir(path string) (int, error) {
	fd, kind, err := openChain(path)
	if err != nil {
		return -1, err
	}
	if kind != "dir" && kind != "mount" {
		syscall.Close(fd)
		return -1, &fs.PathError{Op: "open", Path: path, Err: syscall.ENOTDIR}
	}
	return fd, nil
}

// openChain opens every component from the root downwards with O_NOFOLLOW.
// It returns the descriptor of the last component and its kind. A component
// that cannot be opened as a directory is classified where it is, wherever
// it sits on the path: a symbolic link is reported as "link", a file or
// anything else as "other". The root itself is a valid chain of one
// component.
func openChain(path string) (int, string, error) {
	if !strings.HasPrefix(path, "/") {
		return -1, "", syscall.EINVAL
	}
	fd, err := openat(atFdcwd, "/", directoryFlags, 0)
	if err != nil {
		return -1, "", err
	}
	components := strings.Split(strings.Trim(path, "/"), "/")
	if len(components) == 1 && components[0] == "" {
		components = nil // "/" names the root and nothing below it
	}
	for _, component := range components {
		if component == "" || component == "." || component == ".." {
			syscall.Close(fd)
			return -1, "", syscall.EINVAL
		}
		next, err := openat(fd, component, directoryFlags, 0)
		if err != nil {
			if errors.Is(err, syscall.ENOTDIR) || errors.Is(err, syscall.ELOOP) {
				// With O_DIRECTORY|O_NOFOLLOW the kernel answers ENOTDIR for
				// a regular file and for a symbolic link alike. The component
				// is looked at once more through O_PATH, which opens anything
				// without following a link, so that a link is told from a
				// file; bind turns "link" into ELOOP below.
				kind := componentKind(fd, component)
				syscall.Close(fd)
				return -1, kind, nil
			}
			syscall.Close(fd)
			return -1, "", err
		}
		syscall.Close(fd)
		fd = next
	}
	kind, err := describe(fd)
	if err != nil {
		syscall.Close(fd)
		return -1, "", err
	}
	return fd, kind, nil
}

// componentKind tells what a component is when it could not be opened as
// a directory: "link" for a symbolic link, "other" for anything else.
// Should it vanish in between, the safe answer is "other".
func componentKind(parent int, component string) string {
	fd, err := openat(parent, component, oPath|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if err != nil {
		return "other"
	}
	defer syscall.Close(fd)
	var st syscall.Stat_t
	if err := syscall.Fstat(fd, &st); err != nil {
		return "other"
	}
	if st.Mode&syscall.S_IFMT == syscall.S_IFLNK {
		return "link"
	}
	return "other"
}

// describe tells a mount point from a plain directory: a directory is a
// mount point when its device differs from the device of its parent.
func describe(fd int) (string, error) {
	var st syscall.Stat_t
	if err := syscall.Fstat(fd, &st); err != nil {
		return "", err
	}
	if st.Mode&syscall.S_IFMT != syscall.S_IFDIR {
		return "other", nil
	}
	parent, err := openat(fd, "..", directoryFlags, 0)
	if err != nil {
		return "", err
	}
	defer syscall.Close(parent)
	var up syscall.Stat_t
	if err := syscall.Fstat(parent, &up); err != nil {
		return "", err
	}
	// The parent of the root is the root itself; any other directory whose
	// parent lies on another device is a mount point.
	if st.Dev == up.Dev && st.Ino == up.Ino {
		return "dir", nil
	}
	if st.Dev != up.Dev {
		return "mount", nil
	}
	return "dir", nil
}

// devNumber decodes a dev_t the way the kernel prints it: "major:minor".
func devNumber(dev uint64) string {
	major := uint64(uint32(dev>>8))&0xfff | uint64(uint32(dev>>32))&^0xfff
	minor := uint64(uint32(dev))&0xff | uint64(uint32(dev>>12))&^0xff
	return fmt.Sprintf("%d:%d", major, minor)
}

// readDirNames lists the names in a directory through its descriptor.
func readDirNames(fd int) ([]string, error) {
	var names []string
	buf := make([]byte, 8192)
	for {
		n, err := syscall.ReadDirent(fd, buf)
		if err != nil {
			return nil, err
		}
		if n == 0 {
			return names, nil
		}
		names = append(names, parseDirents(buf[:n])...)
	}
}

// parseDirents reads the linux dirent records: ino(8) off(8) reclen(2)
// type(1) name.
func parseDirents(buf []byte) []string {
	var names []string
	for len(buf) > 0 {
		reclen := int(buf[16]) | int(buf[17])<<8
		if reclen == 0 || reclen > len(buf) {
			break
		}
		name := buf[19:reclen]
		if end := indexZero(name); end >= 0 {
			name = name[:end]
		}
		if string(name) != "." && string(name) != ".." {
			names = append(names, string(name))
		}
		buf = buf[reclen:]
	}
	return names
}

func indexZero(b []byte) int {
	for i, c := range b {
		if c == 0 {
			return i
		}
	}
	return -1
}

func openat(dirfd int, name string, flags int, mode uint32) (int, error) {
	for {
		fd, err := syscall.Openat(dirfd, name, flags, mode)
		if errors.Is(err, syscall.EINTR) {
			continue
		}
		return fd, err
	}
}
