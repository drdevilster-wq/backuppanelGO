//go:build linux

package target

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// The real Linux layer, exercised inside t.TempDir() only.

func openTempDirectory(t *testing.T) *linuxDirectory {
	t.Helper()
	opened, err := hostProbe().openDirectory(t.TempDir())
	if err != nil {
		t.Fatalf("openDirectory: %v", err)
	}
	dir := opened.(*linuxDirectory)
	t.Cleanup(func() { _ = dir.close() })
	return dir
}

func entries(t *testing.T, dir *linuxDirectory) []string {
	t.Helper()
	items, err := os.ReadDir(dir.path)
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	names := make([]string, len(items))
	for i, item := range items {
		names[i] = item.Name()
	}
	return names
}

func TestLinuxProbeSupported(t *testing.T) {
	if err := hostProbe().supported(); err != nil {
		t.Fatalf("supported = %v on Linux", err)
	}
}

func TestLinuxProbeIdentityMatchesStat(t *testing.T) {
	dir := openTempDirectory(t)
	device, inode, err := dir.identity()
	if err != nil {
		t.Fatalf("identity: %v", err)
	}
	var st syscall.Stat_t
	if err := syscall.Stat(dir.path, &st); err != nil {
		t.Fatalf("stat: %v", err)
	}
	want := devID{deviceMajor(st.Dev), deviceMinor(st.Dev)}
	if device.String() != want.String() || inode != st.Ino {
		t.Errorf("identity = %s/%d, want %s/%d", device, inode, want, st.Ino)
	}
}

func TestLinuxProbeFreeBytesIsAvailableToUsers(t *testing.T) {
	dir := openTempDirectory(t)
	free, err := dir.freeBytes()
	if err != nil {
		t.Fatalf("freeBytes: %v", err)
	}
	var fs syscall.Statfs_t
	if err := syscall.Statfs(dir.path, &fs); err != nil {
		t.Fatalf("statfs: %v", err)
	}
	if want := fs.Bavail * uint64(fs.Bsize); free != want {
		t.Errorf("freeBytes = %d, want Bavail %d", free, want)
	}
}

func TestLinuxProbeTemporaryFileIsUnnamedAndReadable(t *testing.T) {
	dir := openTempDirectory(t)
	file, err := dir.createTemporary()
	if err != nil {
		t.Fatalf("createTemporary: %v", err)
	}
	// The file has no name: nothing appears in the directory while it is open.
	if left := entries(t, dir); len(left) != 0 {
		t.Errorf("the temporary file is not unnamed: %q", left)
	}
	data := []byte("probe data, read back through the same descriptor")
	if err := file.writeAll(data); err != nil {
		t.Fatalf("writeAll: %v", err)
	}
	if err := file.sync(); err != nil {
		t.Fatalf("sync: %v", err)
	}
	// Reading needs O_RDWR: a file opened with O_WRONLY cannot be read.
	got, err := file.readBack(len(data))
	if err != nil {
		t.Fatalf("readBack: %v (the file must be opened for reading and writing)", err)
	}
	if !bytes.Equal(got, data) {
		t.Errorf("readBack = %q, want %q", got, data)
	}
	if err := file.close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	if err := file.close(); err != nil {
		t.Errorf("a second close = %v, want nil", err)
	}
}

func TestLinuxProbeRoundTripLeavesNothingBehind(t *testing.T) {
	dir := openTempDirectory(t)
	if err := roundTrip(dir, hostProbe().random); err != nil {
		t.Fatalf("roundTrip: %v", err)
	}
	if left := entries(t, dir); len(left) != 0 {
		t.Errorf("files left behind: %q", left)
	}
}

// failingCloseDirectory hands out a real temporary file whose close fails
// and counts the calls: roundTrip must close it exactly once and report the
// failure.
type failingCloseDirectory struct {
	t   *testing.T
	dir *linuxDirectory
}

func (d *failingCloseDirectory) identity() (devID, uint64, error) { return d.dir.identity() }
func (d *failingCloseDirectory) freeBytes() (uint64, error)       { return d.dir.freeBytes() }
func (d *failingCloseDirectory) stillName(name string) (bool, error) {
	return d.dir.stillName(name)
}
func (d *failingCloseDirectory) close() error { return d.dir.close() }
func (d *failingCloseDirectory) createTemporary() (probeFile, error) {
	file, err := d.dir.createTemporary()
	if err != nil {
		return nil, err
	}
	return &failingCloseFile{t: d.t, probeFile: file}, nil
}

type failingCloseFile struct {
	t *testing.T
	probeFile
	closes int
}

func (f *failingCloseFile) close() error {
	f.closes++
	if f.closes > 1 {
		f.t.Errorf("close called %d times; want exactly one", f.closes)
	}
	_ = f.probeFile.close()
	return os.ErrClosed
}

func TestLinuxProbeRoundTripReportsAFailedClose(t *testing.T) {
	dir := openTempDirectory(t)
	spy := &failingCloseDirectory{t: t, dir: dir}
	err := roundTrip(spy, hostProbe().random)
	if err == nil || !errors.Is(err, os.ErrClosed) {
		t.Fatalf("roundTrip error = %v, want the close error to be reported", err)
	}
}

func TestLinuxProbeOpenRefusesSymlinkAsLastComponent(t *testing.T) {
	base := t.TempDir()
	link := filepath.Join(base, "link")
	if err := os.Symlink(base, link); err != nil {
		t.Skipf("symlinks are not permitted here: %v", err)
	}
	if _, err := hostProbe().openDirectory(link); !errors.Is(err, syscall.ELOOP) && !errors.Is(err, syscall.ENOTDIR) {
		t.Errorf("openDirectory(symlink) error = %v, want ELOOP or ENOTDIR", err)
	}
}

func TestLinuxProbeOpenRefusesSymlinkInTheMiddle(t *testing.T) {
	base := t.TempDir()
	real := filepath.Join(base, "real")
	if err := os.MkdirAll(filepath.Join(real, "inner"), 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	alias := filepath.Join(base, "alias")
	if err := os.Symlink(real, alias); err != nil {
		t.Skipf("symlinks are not permitted here: %v", err)
	}
	// The last component is a real directory; a symbolic link sits before it.
	if _, err := hostProbe().openDirectory(filepath.Join(alias, "inner")); !errors.Is(err, syscall.ELOOP) && !errors.Is(err, syscall.ENOTDIR) {
		t.Errorf("openDirectory through a symbolic link error = %v, want ELOOP or ENOTDIR", err)
	}
}

func TestLinuxProbeStillNameDetectsReplacement(t *testing.T) {
	dir := openTempDirectory(t)
	if same, _ := dir.stillName(dir.path); !same {
		t.Fatalf("stillName must hold for the bound directory")
	}
	moved := dir.path + "-moved"
	if err := os.Rename(dir.path, moved); err != nil {
		t.Fatalf("rename: %v", err)
	}
	if err := os.Mkdir(dir.path, 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if same, err := dir.stillName(dir.path); err != nil || same {
		t.Errorf("stillName = %v, %v; want false for a replaced directory", same, err)
	}
}

func TestLinuxProbeStillNameRefusesSymlinkInTheMiddle(t *testing.T) {
	// The bound directory is reached through a real name; a symbolic link
	// put in its place must make the name unusable, and a link before the
	// last component of a longer name must be refused as well.
	dir := openTempDirectory(t)
	if err := os.Rename(dir.path, dir.path+"-real"); err != nil {
		t.Fatalf("rename: %v", err)
	}
	if err := os.Symlink(dir.path+"-real", dir.path); err != nil {
		t.Skipf("symlinks are not permitted here: %v", err)
	}
	if same, err := dir.stillName(dir.path); err == nil && same {
		t.Errorf("stillName through a symbolic link = true; the name is not the bound directory")
	}
	inner := filepath.Join(dir.path+"-real", "inner")
	if err := os.Mkdir(inner, 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if opened, err := hostProbe().openDirectory(filepath.Join(dir.path, "inner")); err == nil {
		opened.close()
		t.Errorf("openDirectory went through a symbolic link in the middle")
	}
}

func TestLinuxProbeWithoutTmpfileRefusesAndCreatesNothing(t *testing.T) {
	// /dev/shm and other filesystems may lack O_TMPFILE; the probe must then
	// refuse with ErrUnsupported and must not create a named file.
	dir := openTempDirectory(t)
	var st syscall.Statfs_t
	if err := syscall.Fstatfs(dir.fd, &st); err != nil {
		t.Fatalf("statfs: %v", err)
	}
	if probe, err := dir.createTemporary(); err == nil {
		probe.close()
		t.Skip("O_TMPFILE is supported on this filesystem; the refusal cannot be forced here")
	} else if !errors.Is(err, ErrUnsupported) {
		t.Fatalf("createTemporary error = %v, want ErrUnsupported", err)
	}
	if left := entries(t, dir); len(left) != 0 {
		t.Errorf("files left behind: %q", left)
	}
}
