package smbsource

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func TestStartupSweep(t *testing.T) {
	base := filepath.Join(t.TempDir(), "smb")
	var log bytes.Buffer
	scan := func() error {
		return cleanupStale(context.Background(), base, "/proc/self/mountinfo", slog.New(slog.NewTextHandler(&log, nil)))
	}
	if err := scan(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(base); !os.IsNotExist(err) {
		t.Fatal("created absent base")
	}
	mkdir(t, base)
	if err := os.Chmod(base, 0700); err != nil {
		t.Fatal(err)
	}
	path := func(c string) string { return filepath.Join(base, "op-"+strings.Repeat(c, 32)) }
	for _, c := range []string{"a", "b", "c", "d", "e", "f", "0", "1", "2", "X"} {
		if err := os.Mkdir(path(c), 0700); err != nil {
			t.Fatal(err)
		}
	}
	point := func(c string) string { return filepath.Join(path(c), "mnt") }
	cred := func(c string) string { return filepath.Join(path(c), "cred") }
	for _, c := range []string{"a", "d", "f"} {
		if err := os.Mkdir(point(c), 0700); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []string{"a", "c", "0"} {
		if err := os.WriteFile(cred(c), []byte("private-marker"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(t, filepath.Join(point("d"), "keep"))
	write(t, filepath.Join(path("e"), "unknown"))
	if err := os.Chmod(point("f"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(cred("0"), cred("1")); err != nil {
		t.Fatal(err)
	}
	link(t, path("b"), point("2"))
	link(t, path("b"), path("3"))
	link(t, cred("0"), cred("2"))
	sys := linuxSystem{}
	session, err := sys.openBase(base)
	if err != nil {
		t.Fatal(err)
	}
	if !errors.Is(scan(), syscall.EWOULDBLOCK) {
		t.Fatal("sweep did not respect session lock")
	}
	if _, err := os.Stat(cred("a")); err != nil {
		t.Fatal(err)
	}
	session.close()
	for i := 0; i < 2; i++ {
		if err := scan(); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []string{"a", "b", "c"} {
		if _, err := os.Stat(path(c)); !os.IsNotExist(err) {
			t.Fatal(c, err)
		}
	}
	for _, p := range []string{point("d") + "/keep", path("e") + "/unknown", point("f"), cred("0"), cred("1"), cred("2"), point("2"), path("3"), path("X")} {
		if _, err := os.Lstat(p); err != nil {
			t.Fatal(p, err)
		}
	}
	if !strings.Contains(log.String(), "WARN") || strings.Contains(log.String(), "private-marker") {
		t.Fatal("incorrect logging")
	}
}
func TestStaleMount(t *testing.T) {
	p := "/run/backup-panel/smb/op-test"
	m := mountEntry{ID: "10", Device: "0:20", Root: "/", Point: p + "/mnt", FSType: "cifs", Source: "//192.168.0.1/share", Options: "ro,nodev,nosuid,noexec", Super: "rw,vers=3.1.1"}
	if got, err := staleMount([]mountEntry{m}, p); err != nil || got != m {
		t.Fatal(got, err)
	}
	for _, change := range []func(*mountEntry){
		func(x *mountEntry) { x.Root = "/bind" }, func(x *mountEntry) { x.FSType = "ext4" }, func(x *mountEntry) { x.Source = "//host/share" }, func(x *mountEntry) { x.Point = p + "/mnt/sub" }, func(x *mountEntry) { x.Options = "rw" }, func(x *mountEntry) { x.Super = "vers=2.1" },
	} {
		x := m
		change(&x)
		if _, err := staleMount([]mountEntry{x}, p); err == nil {
			t.Fatal(x)
		}
	}
	for _, point := range []string{p, p + "/mnt", p + "/mnt/sub", "/elsewhere"} {
		x := m
		x.ID = "11"
		x.Point = point
		if _, err := staleMount([]mountEntry{m, x}, p); err == nil {
			t.Fatal(point)
		}
	}
}

func TestCleanupRefusesUnsafeBase(t *testing.T) {
	base := t.TempDir()
	for _, mode := range []os.FileMode{0755, 0700 | os.ModeSticky} {
		if err := os.Chmod(base, mode); err != nil {
			t.Fatal(err)
		}
		if err := cleanupStale(context.Background(), base, "/proc/self/mountinfo", slog.Default()); err == nil {
			t.Fatalf("accepted %v", mode)
		}
	}
}
