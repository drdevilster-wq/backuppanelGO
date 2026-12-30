package transfer

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/drdevilster-wq/backuppanelGO/internal/target"
)

func TestMirrorTree(t *testing.T) {
	base := t.TempDir()
	from, to := base+"/source", base+"/target"
	must(t, os.Mkdir(from, 0700))
	must(t, os.Mkdir(to, 0700))
	src := endpoint{path: "/proc/self/fd/3/", local: directory(t, from)}
	dst := directory(t, to)
	run := func() Result {
		r, err := synchronize(context.Background(), src, dst, true, func() error { return nil })
		must(t, err)
		return r
	}
	write := func(name string) { must(t, os.WriteFile(name, []byte("content"), 0600)) }
	write(base + "/outside")
	write(to + "/old")
	must(t, os.Mkdir(to+"/obsolete", 0700))
	write(to + "/obsolete/file")
	must(t, os.Symlink(base, to+"/obsolete/link"))
	if !run().Empty {
		t.Fatal("empty source")
	}
	must(t, os.Symlink(base, from+"/ignored"))
	if !run().Empty {
		t.Fatal("links only")
	}
	if _, err := os.Stat(to + "/old"); err != nil {
		t.Fatal("old data lost")
	}
	names := []string{".hidden", "file", "line\nbreak", " leading ", `literal\#012`, "архив.zip", "sub/child"}
	must(t, os.Mkdir(from+"/sub", 0700))
	for _, name := range names {
		write(from + "/" + name)
	}
	if r := run(); r.Removed != 4 {
		t.Fatal(r)
	}
	if r := run(); r.Removed != 0 || r.TransferredBytes != 0 {
		t.Fatal(r)
	}
	for _, name := range names {
		_, err := os.Stat(to + "/" + name)
		must(t, err)
	}
	if _, err := os.Lstat(to + "/ignored"); !os.IsNotExist(err) {
		t.Fatal("copied link")
	}
	_, err := os.Stat(base + "/outside")
	must(t, err)
	must(t, os.Remove(from+"/file"))
	if r := run(); r.Removed != 1 {
		t.Fatal(r)
	}
}

func TestMirrorRefusesCleanup(t *testing.T) {
	for _, failure := range []string{"empty", "verification", "read", "cancel"} {
		t.Run(failure, func(t *testing.T) {
			if failure == "read" && os.Geteuid() == 0 {
				t.Skip("requires unprivileged user for EACCES")
			}
			from, to := t.TempDir(), t.TempDir()
			must(t, os.WriteFile(from+"/only", []byte("file"), 0600))
			must(t, os.WriteFile(to+"/keep", []byte("old"), 0600))
			src := endpoint{path: "/proc/self/fd/3/", local: directory(t, from)}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			calls := 0
			_, err := synchronize(ctx, src, directory(t, to), true, func() error {
				calls++
				if calls == 1 {
					if failure == "empty" {
						must(t, os.Remove(from+"/only"))
					}
					if failure == "read" {
						must(t, os.Chmod(from+"/only", 0))
					}
				}
				if calls == 2 {
					if failure == "verification" {
						return errors.New("destination changed")
					}
					if failure == "cancel" {
						cancel()
					}
				}
				return nil
			})
			if err == nil {
				t.Fatal("missing failure")
			}
			data, err := os.ReadFile(to + "/keep")
			if err != nil || string(data) != "old" {
				t.Fatal("cleanup ran")
			}
		})
	}
}

func TestManifestRejectsPartial(t *testing.T) {
	for _, names := range []string{"", "../outside", "a/../b", "/other", "a//b", "a\x00b"} {
		if newManifest().add(".f          "+names) == nil {
			t.Fatal(names)
		}
	}
	m := newManifest()
	m.summary = &summary{}
	for _, b := range []byte(".d          ./\n.f          abc\n\nNumber of files: 2\n") {
		_, err := m.Write([]byte{b})
		must(t, err)
	}
	if m.validate(stats{files: 2, dirs: 1}) == nil {
		t.Fatal("truncated")
	}
	must(t, m.validate(stats{files: 1, dirs: 1}))
}

func testDiskUUID(t *testing.T) string {
	t.Helper()
	id := os.Getenv("PANEL_TEST_UUID")
	if id == "" {
		t.Fatal("set PANEL_TEST_UUID to the UUID of the isolated test disk")
	}
	return id
}

// Optional: the caller provisions a fresh, empty directory on the lab
// disk. Nothing here may select an existing job or an arbitrary path.
func TestLabMirror(t *testing.T) {
	path := os.Getenv("PANEL_TEST_MIRROR")
	if path == "" {
		t.Skip("requires private COLD test mount")
	}
	if filepath.Dir(path) != "/mnt/cold" || !strings.HasPrefix(path, "/mnt/cold/panel-mirror.") {
		t.Fatal("wrong lab path")
	}
	req := target.Request{Path: path, UUID: testDiskUUID(t)}
	dst, err := target.BindTransfer(context.Background(), req)
	must(t, err)
	defer dst.Close()
	entries, err := dst.ReadDir(-1)
	must(t, err)
	if len(entries) != 0 {
		t.Fatal("not empty")
	}
	from := t.TempDir()
	must(t, os.WriteFile(from+"/archive.zip", []byte("data"), 0600))
	must(t, os.WriteFile(path+"/stale", []byte("old"), 0600))
	src := endpoint{path: "/proc/self/fd/3/", local: directory(t, from)}
	ctx := context.Background()
	res, err := synchronize(ctx, src, dst, true, func() error { return target.VerifyTransfer(ctx, req, dst) })
	must(t, err)
	if res.Removed != 1 || res.TransferredBytes != 4 {
		t.Fatal(res)
	}
	data, err := os.ReadFile(path + "/archive.zip")
	must(t, err)
	if string(data) != "data" {
		t.Fatal("wrong bytes")
	}
	wrong := req
	wrong.UUID = "abcd1234-0000-4000-8000-000000000001"
	if target.VerifyTransfer(ctx, wrong, dst) == nil {
		t.Fatal("wrong UUID accepted")
	}
	req.OtherJobs = []string{path + "/child"}
	if target.VerifyTransfer(ctx, req, dst) == nil {
		t.Fatal("nested destination accepted")
	}
}
