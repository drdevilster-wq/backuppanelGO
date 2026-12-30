//go:build linux

package mount

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// The real Linux layer, exercised inside t.TempDir() only. mount(2) and
// umount(2) are not called here: they need privileges and a spare disk.

func TestLinuxSystemSupported(t *testing.T) {
	if err := hostSystem().supported(); err != nil {
		t.Fatalf("supported = %v on Linux", err)
	}
}

// The root is a valid chain of one component: protectedPathsClear walks
// every path up to "/" and inspects it, which used to fail with EINVAL.
func TestLinuxInspectAcceptsTheRoot(t *testing.T) {
	sys := linuxSystem{}
	kind, err := sys.inspect("/")
	if err != nil || kind != "dir" {
		t.Fatalf("inspect(%q) = %q, %v; want dir", "/", kind, err)
	}
	held, err := sys.bind("/")
	if err != nil {
		t.Fatalf("bind(%q): %v", "/", err)
	}
	defer held.close()
	if held.name() != "/" {
		t.Errorf("name = %q, want /", held.name())
	}
	if _, err := held.entries(); err != nil {
		t.Errorf("entries(/) = %v", err)
	}
}

func TestLinuxInspectWalksTheChain(t *testing.T) {
	sys := linuxSystem{}
	base := t.TempDir()
	inner := filepath.Join(base, "inner")
	if err := os.Mkdir(inner, 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	file := filepath.Join(inner, "file")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}
	link := filepath.Join(base, "link")
	if err := os.Symlink(inner, link); err != nil {
		t.Skipf("symlinks are not permitted here: %v", err)
	}
	cases := map[string]string{
		base:                        "dir",
		inner:                       "dir",
		file:                        "other",
		link:                        "link",
		filepath.Join(base, "x"):    "",
		filepath.Join(link, "file"): "link",
	}
	for path, want := range cases {
		if got, err := sys.inspect(path); err != nil || got != want {
			t.Errorf("inspect(%q) = %q, %v; want %q", path, got, err, want)
		}
	}
	if _, err := sys.inspect("relative/path"); !errors.Is(err, syscall.EINVAL) {
		t.Errorf("inspect(relative) error = %v, want EINVAL", err)
	}
}

func TestLinuxBindGivesADescriptorName(t *testing.T) {
	sys := linuxSystem{}
	base := t.TempDir()
	if err := os.WriteFile(filepath.Join(base, "file"), []byte("x"), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}
	held, err := sys.bind(base)
	if err != nil {
		t.Fatalf("bind: %v", err)
	}
	defer held.close()
	if !strings.HasPrefix(held.path(), "/proc/self/fd/") {
		t.Errorf("path = %q, want /proc/self/fd/N", held.path())
	}
	// The name for umount(2) is the validated absolute path, never the
	// /proc/self/fd symlink: the two differ, and only the name is a real
	// directory path.
	if held.name() != base {
		t.Errorf("name = %q, want %q", held.name(), base)
	}
	if held.name() == held.path() {
		t.Errorf("name and path must differ: %q", held.name())
	}
	// The name resolves to the very directory: opening it again gives the
	// same device and inode.
	info, err := os.Stat(held.path())
	if err != nil || !info.IsDir() {
		t.Fatalf("stat(%s) = %v, %v; want the bound directory", held.path(), info, err)
	}
	want, _ := os.Stat(base)
	if !os.SameFile(info, want) {
		t.Errorf("the descriptor name is not the bound directory")
	}
	names, err := held.entries()
	if err != nil || len(names) != 1 || names[0] != "file" {
		t.Errorf("entries = %q, %v; want [file]", names, err)
	}
	device, err := held.device()
	if err != nil || device == "" || !strings.Contains(device, ":") {
		t.Errorf("device = %q, %v; want major:minor", device, err)
	}
	var st syscall.Stat_t
	if err := syscall.Stat(base, &st); err != nil {
		t.Fatalf("stat: %v", err)
	}
	if device != devNumber(uint64(st.Dev)) {
		t.Errorf("device = %q, want %q", device, devNumber(uint64(st.Dev)))
	}
	// A file and a missing name are refused.
	if _, err := sys.bind(filepath.Join(base, "file")); !errors.Is(err, syscall.ENOTDIR) {
		t.Errorf("bind(file) error = %v, want ENOTDIR", err)
	}
	if _, err := sys.bind(filepath.Join(base, "missing")); !errors.Is(err, syscall.ENOENT) {
		t.Errorf("bind(missing) error = %v, want ENOENT", err)
	}
	link := filepath.Join(base, "link")
	if err := os.Symlink(base, link); err == nil {
		if _, err := sys.bind(link); !errors.Is(err, syscall.ELOOP) {
			t.Errorf("bind(symlink) error = %v, want ELOOP", err)
		}
	}
}

func TestLinuxMakeDirectoryNeverRemoves(t *testing.T) {
	sys := linuxSystem{}
	base := t.TempDir()
	if err := sys.makeDirectory(base, "new"); err != nil {
		t.Fatalf("makeDirectory: %v", err)
	}
	if err := sys.makeDirectory(base, "new"); !errors.Is(err, syscall.EEXIST) {
		t.Errorf("makeDirectory twice error = %v, want EEXIST", err)
	}
	// The layer has no way to remove anything: the directory is still there.
	if _, err := os.Stat(filepath.Join(base, "new")); err != nil {
		t.Errorf("the directory disappeared: %v", err)
	}
}

func TestLinuxDeviceOfARegularFile(t *testing.T) {
	sys := linuxSystem{}
	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}
	if _, err := sys.device(file); err == nil {
		t.Errorf("device(file) returned no error")
	}
	if _, err := sys.device(filepath.Join(t.TempDir(), "missing")); err == nil {
		t.Errorf("device(missing) returned no error")
	}
}
