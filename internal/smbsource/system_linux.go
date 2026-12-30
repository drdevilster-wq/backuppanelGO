//go:build linux

package smbsource

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"
	"unsafe"
)

const (
	// outputLimit is what mount.cifs may write before its output is cut:
	// a diagnosis, not a transcript.
	outputLimit = 64 * 1024
	// waitDelay bounds how long mount.cifs may take to let go of its output
	// once it was killed.
	waitDelay = 2 * time.Second
	// baseMode is the mode of the base directory and of every directory the
	// operation makes: the owner alone.
	baseMode = 0o700

	umountNoFollow = 0x8      // UMOUNT_NOFOLLOW of the Linux ABI, not exported by syscall
	atRemoveDir    = 0x200    // AT_REMOVEDIR, not exported by syscall for Linux
	atFdcwd        = -100     // AT_FDCWD, not exported by syscall for Linux
	oPath          = 0x200000 // O_PATH on linux, not exported by syscall: opens anything without reading it

	// directoryFlags open a directory without following a symbolic link as
	// its last component, and keep the descriptor from the children.
	directoryFlags = syscall.O_RDONLY | syscall.O_DIRECTORY | syscall.O_NOFOLLOW | syscall.O_CLOEXEC
	// fileFlags create the credentials file: exactly once, never through a
	// link, and closed in the children.
	fileFlags = syscall.O_WRONLY | syscall.O_CREAT | syscall.O_EXCL | syscall.O_NOFOLLOW | syscall.O_CLOEXEC
)

// hostSystem is the Linux operating-system layer.
func hostSystem(Options) (system, error) { return linuxSystem{}, nil }

type linuxSystem struct{}

func (linuxSystem) supported() error { return nil }

// helper is the path of the utility: it is looked up once, and what runs is
// that path.
func (linuxSystem) helper(name string) (string, error) {
	path, err := exec.LookPath(name)
	if err != nil {
		return "", fmt.Errorf("%s not found in PATH; the SMB source needs cifs-utils", name)
	}
	return path, nil
}

// openBase opens the base directory component by component without
// following a symbolic link, makes the directories of its path that are
// missing, and refuses it unless it is the service user's own with the
// owner alone in it: the credentials files are written below it.
func (linuxSystem) openBase(path string) (bound, error) {
	fd, err := openChainMake(path)
	if err != nil {
		return nil, err
	}
	dir := &linuxDir{fd: fd, path: path}
	if err := dir.protected(); err != nil {
		dir.close()
		return nil, fmt.Errorf("%s %w", path, err)
	}
	// Keep startup cleanup out while any session holds this directory.
	if err := syscall.Flock(fd, syscall.LOCK_SH|syscall.LOCK_NB); err != nil {
		dir.close()
		return nil, fmt.Errorf("cannot lock SMB workspace: %w", err)
	}
	return dir, nil
}

func (linuxSystem) readMounts(file string) ([]mountEntry, error) {
	raw, err := os.ReadFile(file)
	if err != nil {
		return nil, fmt.Errorf("cannot read %s: %w", file, err)
	}
	mounts, err := parseMountinfo(raw)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", file, err)
	}
	return mounts, nil
}

func (linuxSystem) unmount(name string) error {
	// umount(2) by the validated absolute name: no MNT_FORCE, no
	// MNT_DETACH, and the last component is not followed should it have
	// become a symbolic link since it was checked.
	err := syscall.Unmount(name, umountNoFollow)
	switch {
	case err == nil:
		return nil
	case errors.Is(err, syscall.EBUSY):
		return fmt.Errorf("%w: %v", errMountBusy, err)
	default:
		return &fs.PathError{Op: "unmount", Path: name, Err: err}
	}
}

// run starts mount.cifs and waits until it is gone. When the context ends
// first, the utility is killed, not asked: it holds nothing to clean up,
// and it must not outlive the mount it may have made. The password is in
// neither the arguments nor the environment; the standard input is the null
// device, so that nothing is ever read from a terminal.
func (linuxSystem) run(ctx context.Context, path string, args, env []string) (utilityOutput, error) {
	cmd := exec.CommandContext(ctx, path, args...)
	cmd.Env = env
	cmd.WaitDelay = waitDelay
	var out, errOut cappedBuffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	err := cmd.Run()
	if ctx.Err() != nil {
		return utilityOutput{}, ctx.Err()
	}
	if err == nil {
		return utilityOutput{Stdout: out.String(), Stderr: errOut.String()}, nil
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return utilityOutput{Status: exit.ExitCode(), Stdout: out.String(), Stderr: errOut.String()}, nil
	}
	return utilityOutput{}, fmt.Errorf("cannot run %s: %w", path, err)
}

// cappedBuffer keeps the first outputLimit bytes of what a utility writes.
type cappedBuffer struct {
	data []byte
}

func (b *cappedBuffer) Write(p []byte) (int, error) {
	n := len(p)
	if room := outputLimit - len(b.data); room > 0 {
		if len(p) > room {
			p = p[:room]
		}
		b.data = append(b.data, p...)
	}
	return n, nil // what is cut is not reported as unwritten: the writer would take it for a failure
}

func (b *cappedBuffer) String() string { return string(b.data) }

// linuxDir is a directory held by a descriptor.
type linuxDir struct {
	fd   int
	path string
}

func (d *linuxDir) name() string { return d.path }

func (d *linuxDir) stat() (syscall.Stat_t, error) {
	var st syscall.Stat_t
	if err := syscall.Fstat(d.fd, &st); err != nil {
		return st, &fs.PathError{Op: "fstat", Path: d.path, Err: err}
	}
	return st, nil
}

// protected reports why the directory may not hold credentials files: it
// is not the service user's, or others may enter it.
func (d *linuxDir) protected() error {
	st, err := d.stat()
	if err != nil {
		return err
	}
	if int(st.Uid) != os.Geteuid() {
		return fmt.Errorf("is owned by uid %d and not by the service user, uid %d", st.Uid, os.Geteuid())
	}
	mode := st.Mode & 07777
	if mode != baseMode {
		return fmt.Errorf("has mode %04o; it must be %04o: it holds the credentials files", mode, baseMode)
	}
	return nil
}

// identity is the device and the inode of the directory itself.
func (d *linuxDir) identity() (string, error) {
	st, err := d.stat()
	if err != nil {
		return "", err
	}
	return devNumber(uint64(st.Dev)) + ":" + fmt.Sprint(st.Ino), nil
}

// device is the device of the directory as the process sees it: fstat of
// the descriptor, so a symbolic link is never followed.
func (d *linuxDir) device() (string, error) {
	st, err := d.stat()
	if err != nil {
		return "", err
	}
	return devNumber(uint64(st.Dev)), nil
}

func (d *linuxDir) entries() ([]string, error) { return readDirNames(d.fd) }

func (d *linuxDir) directory(name string) (bound, error) {
	dir, err := d.child(name)
	if err != nil {
		return nil, err
	}
	return dir, nil
}

func (d *linuxDir) makeDirectory(name string, mode fs.FileMode) (bound, error) {
	if err := syscall.Mkdirat(d.fd, name, uint32(mode.Perm())); err != nil {
		return nil, &fs.PathError{Op: "mkdirat", Path: d.path + "/" + name, Err: err}
	}
	dir, err := d.child(name)
	if err != nil {
		return nil, err
	}
	// Exactly the permission bits that were asked for, whatever the umask.
	if err := syscall.Fchmod(dir.fd, uint32(mode.Perm())); err != nil {
		dir.close()
		return nil, &fs.PathError{Op: "fchmod", Path: dir.path, Err: err}
	}
	return dir, nil
}

func (d *linuxDir) writeFile(name string, data []byte, mode fs.FileMode) (result error) {
	path := d.path + "/" + name
	fd, err := openat(d.fd, name, fileFlags, uint32(mode.Perm()))
	if err != nil {
		return &fs.PathError{Op: "create", Path: path, Err: err}
	}
	// Exactly the permission bits that were asked for, whatever the umask.
	defer func() {
		if result != nil {
			result = errors.Join(result, d.remove(name))
		}
	}()
	if err := syscall.Fchmod(fd, uint32(mode.Perm())); err != nil {
		syscall.Close(fd)
		return &fs.PathError{Op: "fchmod", Path: path, Err: err}
	}
	n, writeErr := syscall.Write(fd, data)
	if writeErr == nil && n != len(data) {
		writeErr = errors.New("short write")
	}
	if closeErr := syscall.Close(fd); writeErr == nil {
		writeErr = closeErr
	}
	if writeErr != nil {
		return &fs.PathError{Op: "write", Path: path, Err: writeErr}
	}
	return nil
}

func (d *linuxDir) remove(name string) error {
	return d.unlink(name, 0)
}

func (d *linuxDir) removeDirectory(name string) error {
	return d.unlink(name, atRemoveDir)
}

func (d *linuxDir) unlink(name string, flags int) error {
	if err := unlinkat(d.fd, name, flags); err != nil {
		return &fs.PathError{Op: "unlinkat", Path: d.path + "/" + name, Err: err}
	}
	return nil
}

func (d *linuxDir) close() error {
	if d.fd < 0 {
		return nil
	}
	err := syscall.Close(d.fd)
	d.fd = -1
	return err
}

// unlinkat is unlinkat(2) with its flags, which the standard library does
// not hand down: 0 for a file, AT_REMOVEDIR for an empty directory. The
// last component of the name is never a symbolic link that is followed.
func unlinkat(dirfd int, name string, flags int) error {
	pointer, err := syscall.BytePtrFromString(name)
	if err != nil {
		return err
	}
	_, _, errno := syscall.Syscall(syscall.SYS_UNLINKAT, uintptr(dirfd), uintptr(unsafe.Pointer(pointer)), uintptr(flags))
	if errno != 0 {
		return errno
	}
	return nil
}

// child opens a directory below this one without following a link. A
// symbolic link is ELOOP, a file ENOTDIR: the two are told apart so that
// nothing is ever followed.
func (d *linuxDir) child(name string) (*linuxDir, error) {
	fd, err := openat(d.fd, name, directoryFlags, 0)
	if err != nil {
		why := err
		if errors.Is(err, syscall.ENOTDIR) || errors.Is(err, syscall.ELOOP) {
			why = syscall.ENOTDIR
			if componentKind(d.fd, name) == "link" {
				why = syscall.ELOOP
			}
		}
		return nil, &fs.PathError{Op: "openat", Path: d.path + "/" + name, Err: why}
	}
	return &linuxDir{fd: fd, path: d.path + "/" + name}, nil
}

// openChainMake opens every component from the root downwards with
// O_NOFOLLOW and makes the ones that are missing with baseMode; a symbolic
// link anywhere is refused.
func openChainMake(path string) (int, error) {
	if !strings.HasPrefix(path, "/") {
		return -1, &fs.PathError{Op: "openat", Path: path, Err: syscall.EINVAL}
	}
	fd, err := openat(atFdcwd, "/", directoryFlags, 0)
	if err != nil {
		return -1, &fs.PathError{Op: "openat", Path: "/", Err: err}
	}
	components := strings.Split(strings.Trim(path, "/"), "/")
	if len(components) == 1 && components[0] == "" {
		components = nil // "/" names the root and nothing below it
	}
	for i, component := range components {
		if component == "" || component == "." || component == ".." {
			syscall.Close(fd)
			return -1, &fs.PathError{Op: "openat", Path: path, Err: syscall.EINVAL}
		}
		prefix := "/" + strings.Join(components[:i+1], "/")
		next, err := openat(fd, component, directoryFlags, 0)
		made := false
		if errors.Is(err, syscall.ENOENT) {
			if err := syscall.Mkdirat(fd, component, baseMode); err != nil && !errors.Is(err, syscall.EEXIST) {
				syscall.Close(fd)
				return -1, &fs.PathError{Op: "mkdirat", Path: prefix, Err: err}
			}
			made = true
			next, err = openat(fd, component, directoryFlags, 0)
		}
		if err != nil {
			why := syscall.ENOTDIR
			if componentKind(fd, component) == "link" {
				why = syscall.ELOOP
			}
			syscall.Close(fd)
			return -1, &fs.PathError{Op: "openat", Path: prefix, Err: why}
		}
		syscall.Close(fd)
		fd = next
		if made {
			// Exactly the permission bits, whatever the umask.
			if err := syscall.Fchmod(fd, baseMode); err != nil {
				syscall.Close(fd)
				return -1, &fs.PathError{Op: "fchmod", Path: prefix, Err: err}
			}
		}
	}
	return fd, nil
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

var _ system = linuxSystem{}
var _ bound = (*linuxDir)(nil)
