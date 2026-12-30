package transfer

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/drdevilster-wq/backuppanelGO/internal/source"
)

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
func directory(t *testing.T, path string) *os.File {
	f, err := os.Open(path)
	must(t, err)
	t.Cleanup(func() { f.Close() })
	return f
}
func TestLocalPasses(t *testing.T) {
	root := t.TempDir()
	from, to := filepath.Join(root, "input"), filepath.Join(root, "output")
	must(t, os.Mkdir(from, 0700))
	must(t, os.Mkdir(to, 0700))
	dst := directory(t, to)
	src := endpoint{path: "/proc/self/fd/3/", local: directory(t, from)}
	verify := func() error { return nil }
	ctx := context.Background()
	run := func() Result { r, err := passes(ctx, src, dst, verify); must(t, err); return r }
	if !run().Empty {
		t.Fatal("empty directory")
	}
	must(t, os.Symlink("/etc/passwd", from+"/link"))
	if !run().Empty {
		t.Fatal("link only")
	}
	must(t, os.Mkdir(from+"/empty", 0700))
	if run().Empty {
		t.Fatal("empty subdirectory")
	}
	must(t, os.WriteFile(from+"/.hidden", nil, 0755))
	must(t, os.WriteFile(from+"/file", []byte("hello"), 0755))
	must(t, os.WriteFile(to+"/keep", []byte("keep"), 0600))
	stamp := time.Unix(1600000000, 0)
	must(t, os.Chtimes(from+"/file", stamp, stamp))
	r := run()
	if r.TransferredBytes != 5 || r.PlannedBytes != 5 {
		t.Fatal(r)
	}
	if _, err := os.Lstat(to + "/link"); !os.IsNotExist(err) {
		t.Fatal("symlink copied")
	}
	for _, p := range []string{"keep", "empty", ".hidden"} {
		_, err := os.Stat(to + "/" + p)
		must(t, err)
	}
	info, err := os.Stat(to + "/file")
	must(t, err)
	if !info.ModTime().Equal(stamp) || info.Mode().Perm() != 0600 {
		t.Fatal(info)
	}
	if run().TransferredBytes != 0 {
		t.Fatal("unchanged file transferred")
	}
	must(t, os.WriteFile(from+"/file", []byte("world"), 0600))
	must(t, os.Chtimes(from+"/file", stamp, stamp))
	if run().TransferredBytes != 0 {
		t.Fatal("unexpected checksum mode")
	}
	data, err := os.ReadFile(to + "/file")
	must(t, err)
	if string(data) != "hello" {
		t.Fatal("expected quick check")
	}
	must(t, os.Chtimes(from+"/file", stamp.Add(time.Hour), stamp.Add(time.Hour)))
	if run().TransferredBytes != 5 {
		t.Fatal("mtime change ignored")
	}
	data, err = os.ReadFile(to + "/file")
	must(t, err)
	if string(data) != "world" {
		t.Fatal("wrong bytes")
	}
	ctx, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := passes(ctx, src, dst, verify); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestRemoteTransport(t *testing.T) {
	root := t.TempDir()
	from := root + "/source ' space"
	must(t, os.Mkdir(from, 0700))
	must(t, os.WriteFile(from+"/one", []byte("abc"), 0600))
	script := root + "/transport"
	// Local stand-in for ssh: check the remote host argument and invoke the
	// actual rsync sender. No network or saved credentials are used.
	must(t, os.WriteFile(script, []byte("#!/bin/sh\nwhile [ $# -gt 0 ] && [ \"$1\" != 192.0.2.1 ]; do shift; done\nshift || exit 1\nexec \"$@\"\n"), 0700))
	src, err := sshEndpoint(source.Config{Host: "192.0.2.1", Path: from, SSH: &source.SSHOptions{Login: "alice", Password: "dummy-marker"}})
	must(t, err)
	if strings.Contains(src.shell, "dummy-marker") || !strings.Contains(src.shell, "StrictHostKeyChecking=yes") {
		t.Fatal("invalid transport")
	}
	src.shell = strings.Replace(src.shell, " ssh -T", " "+script+" -T", 1)
	dst := directory(t, t.TempDir())
	r, err := passes(context.Background(), src, dst, func() error { return nil })
	must(t, err)
	if r.TransferredBytes != 3 {
		t.Fatal(r)
	}
	must(t, os.WriteFile(from+"/one", []byte("xyz"), 0600))
	report, err := compareRoot(context.Background(), dst, Request{}, false, false, func() error { return nil }, func(run func(endpoint) error) error { return run(src) })
	must(t, err)
	if report.Changed.Count != 1 || report.Changed.Names[0] != "one" {
		t.Fatal(report)
	}
}

func TestRefusalBeforeWriting(t *testing.T) {
	dir := t.TempDir()
	must(t, os.WriteFile(dir+"/one", []byte("abc"), 0600))
	dst := directory(t, t.TempDir())
	src := endpoint{path: "/proc/self/fd/3/", local: directory(t, dir)}
	changed := errors.New("changed")
	_, err := passes(context.Background(), src, dst, func() error { return changed })
	if !errors.Is(err, changed) {
		t.Fatal(err)
	}
	if _, err := os.Stat(dst.Name() + "/one"); !os.IsNotExist(err) {
		t.Fatal("plan wrote a file")
	}
	src.path = "/proc/self/fd/3/absent/"
	_, err = invoke(context.Background(), src, dst, true)
	var fail *Failure
	if !errors.As(err, &fail) || fail.Code != 23 || fail.Phase != "plan" {
		t.Fatal(err)
	}
}

func TestCancellationDuringTransfer(t *testing.T) {
	dir := t.TempDir()
	script := dir + "/transport"
	must(t, os.WriteFile(script, []byte("#!/bin/sh\nexec sleep 30\n"), 0700))
	dst := directory(t, t.TempDir())
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	_, err := invoke(ctx, endpoint{shell: script, path: "192.0.2.1:/test/"}, dst, true)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
}
