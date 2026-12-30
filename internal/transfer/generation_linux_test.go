package transfer

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/drdevilster-wq/backuppanelGO/internal/config"
	"github.com/drdevilster-wq/backuppanelGO/internal/target"
)

func TestGenerationRotation(t *testing.T) {
	base := t.TempDir()
	req := Request{ID: 42, Destination: target.Request{Path: base, UUID: "test"}}
	ctx := context.Background()
	verify := func() error { return nil }
	var root *os.File
	if lab := os.Getenv("PANEL_TEST_GENERATIONS"); lab != "" {
		if filepath.Dir(lab) != "/mnt/cold" || !strings.HasPrefix(lab, "/mnt/cold/panel-generations.") {
			t.Fatal("wrong test path")
		}
		base = lab
		req.Destination = target.Request{Path: lab, UUID: testDiskUUID(t)}
		var err error
		root, err = target.BindTransfer(ctx, req.Destination)
		must(t, err)
		defer root.Close()
		verify = func() error { return target.VerifyTransfer(ctx, req.Destination, root) }
	} else {
		root = directory(t, base)
	}
	entries, err := os.ReadDir(base)
	must(t, err)
	if len(entries) != 0 {
		t.Fatal("expected empty lab root")
	}
	from := t.TempDir()
	src := endpoint{path: "/proc/self/fd/3/", local: directory(t, from)}
	session := func(run func(endpoint) error) error { return run(src) }
	opt := GenerationOptions{At: time.Date(2026, 1, 1, 3, 0, 0, 0, time.UTC), Attempt: "test", Record: func(config.Phase, string) error { return nil }}
	run := func() Result {
		g, err := inspectRoot(root, req, opt.HasSuccess, verify)
		must(t, err)
		result, err := g.publish(ctx, opt, session)
		must(t, err)
		return result
	}
	write := func(name, value string) { must(t, os.WriteFile(from+"/"+name, []byte(value), 0600)) }
	if !run().Empty {
		t.Fatal("empty source")
	}
	write("archive", "unchanged")
	write("other", "first")
	a := run()
	opt.HasSuccess = true
	write("other", "second")
	b := run()
	if a.Generation != "2026-01-01_0300" || b.Generation != a.Generation+"_01" || b.TransferredBytes != 6 || b.PlannedBytes != 6 {
		t.Fatal(a, b)
	}
	info := func(gen, name string) os.FileInfo {
		f, err := os.Stat(base + "/" + gen + "/" + name)
		must(t, err)
		return f
	}
	if !os.SameFile(info(a.Generation, "archive"), info(b.Generation, "archive")) || os.SameFile(info(a.Generation, "other"), info(b.Generation, "other")) {
		t.Fatal("wrong inode reuse")
	}
	raw, err := os.ReadFile(base + "/" + a.Generation + "/other")
	must(t, err)
	if string(raw) != "first" {
		t.Fatal("old generation changed")
	}
	g, err := inspectRoot(root, req, true, verify)
	must(t, err)
	stale := "stale"
	opt.ExpectedOldest = &stale
	if _, err = g.publish(ctx, opt, session); !errors.Is(err, ErrRotationChanged) {
		t.Fatal(err)
	}
	opt.ExpectedOldest = &a.Generation
	must(t, os.Remove(from+"/other"))
	c := run()
	if c.Retired != a.Generation || c.TransferredBytes != 0 {
		t.Fatal(c)
	}
	if _, err = os.Stat(base + "/" + a.Generation); !os.IsNotExist(err) {
		t.Fatal("rotation failed")
	}
	if _, err = os.Stat(base + "/" + c.Generation + "/other"); !os.IsNotExist(err) {
		t.Fatal("deleted source file reappeared")
	}
	if !os.SameFile(info(b.Generation, "archive"), info(c.Generation, "archive")) {
		t.Fatal("lost hard link")
	}
	g, err = inspectRoot(root, req, true, verify)
	must(t, err)
	if g.oldest() != b.Generation {
		t.Fatal(g.state)
	}
	t.Log("shared inode verified, retired", a.Generation, "retained", g.state.Generations)
	// Simulate cleanup failing after the data transfer.
	opt.ExpectedOldest = nil
	opt.At = opt.At.Add(time.Minute)
	aborted := errors.New("connection cleanup failed")
	_, err = g.publish(ctx, opt, func(run func(endpoint) error) error {
		if err := run(src); err != nil {
			return err
		}
		return aborted
	})
	if !errors.Is(err, aborted) {
		t.Fatal(err)
	}
	info(b.Generation, "archive")
	info(c.Generation, "archive")
	if _, err = inspectRoot(root, req, true, verify); !errors.Is(err, ErrLayout) {
		t.Fatal("restart accepted unfinished generation")
	}
}

func TestRejectForeignGeneration(t *testing.T) {
	dir := t.TempDir()
	f := directory(t, dir)
	req := Request{ID: 7}
	verify := func() error { return nil }
	if _, err := inspectRoot(f, req, true, verify); !errors.Is(err, ErrLayout) {
		t.Fatal("missing marker")
	}
	must(t, os.Symlink(t.TempDir(), dir+"/foreign"))
	if _, err := inspectRoot(f, req, false, verify); !errors.Is(err, ErrLayout) {
		t.Fatal("foreign directory")
	}
}

func TestRotationRecordFailure(t *testing.T) {
	base := t.TempDir()
	root := directory(t, base)
	req := Request{ID: 1, Destination: target.Request{UUID: "test"}}
	from := t.TempDir()
	must(t, os.WriteFile(from+"/file", []byte("immutable"), 0600))
	src := endpoint{path: "/proc/self/fd/3/", local: directory(t, from)}
	denied := errors.New("state not durable")
	for i := 0; i < 3; i++ {
		g, err := inspectRoot(root, req, i > 0, func() error { return nil })
		must(t, err)
		opt := GenerationOptions{At: time.Date(2026, 1, 1, 1, i, 0, 0, time.UTC), Attempt: "test", Record: func(p config.Phase, name string) error {
			if p == config.Rotating {
				return denied
			}
			return nil
		}}
		_, err = g.publish(context.Background(), opt, func(run func(endpoint) error) error { return run(src) })
		if i < 2 {
			must(t, err)
		} else if !errors.Is(err, denied) {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"2026-01-01_0100", "2026-01-01_0101", "2026-01-01_0102"} {
		data, err := os.ReadFile(base + "/" + name + "/file")
		if err != nil || string(data) != "immutable" {
			t.Fatal(name, err)
		}
	}
	if _, err := inspectRoot(root, req, true, func() error { return nil }); !errors.Is(err, ErrLayout) {
		t.Fatal("interrupted publication accepted")
	}
}
