package transfer

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"testing"
	"time"

	"github.com/drdevilster-wq/backuppanelGO/internal/target"
)

func TestChecksumComparison(t *testing.T) {
	for _, scheduled := range []bool{false, true} {
		name := "mirror"
		if scheduled {
			name = "latest"
		}
		t.Run(name, func(t *testing.T) {
			src, base := t.TempDir()+"/", t.TempDir()+"/"
			dst := base
			root := directory(t, base)
			ctx := context.Background()
			verify := func() error { return nil }
			session := func(run func(endpoint) error) error {
				return run(endpoint{path: "/proc/self/fd/3/", local: directory(t, src)})
			}
			req := Request{ID: 1, Destination: target.Request{UUID: "u"}}
			compare := func() (Comparison, error) { return compareRoot(ctx, root, req, scheduled, scheduled, verify, session) }
			const latest = "2026-01-03_0000"
			if scheduled {
				if _, err := compareRoot(ctx, root, req, true, false, verify, session); !errors.Is(err, ErrNoGeneration) {
					t.Fatal(err)
				}
				m := marker{Job: 1, UUID: "u", Version: 1, Phase: "idle", Generations: []string{"2026-01-02_0000", latest}}
				for _, n := range m.Generations {
					must(t, os.Mkdir(base+n, 0700))
				}
				raw, err := json.Marshal(m)
				must(t, err)
				must(t, os.WriteFile(base+markerName, raw, 0600))
				dst = base + latest + "/"
			}
			stamp := time.Unix(1600000000, 0)
			write := func(path, text string) {
				must(t, os.WriteFile(path, []byte(text), 0600))
				must(t, os.Chtimes(path, stamp, stamp))
			}
			check := func(path, text string) {
				data, err := os.ReadFile(path)
				must(t, err)
				info, err := os.Stat(path)
				must(t, err)
				if info.Size() != int64(len(text)) || sha256.Sum256(data) != sha256.Sum256([]byte(text)) || !stamp.Equal(info.ModTime()) {
					t.Fatal("contents or timestamp changed", path)
				}
			}
			blank, err := compare()
			must(t, err)
			if !reflect.DeepEqual(blank.Equal, FileGroup{}) || blank.SourceOnly.Count+blank.BackupOnly.Count+blank.Changed.Count != 0 {
				t.Fatal(blank)
			}
			write(dst+"archive.zip", "hello")
			empty, err := compare()
			must(t, err)
			if empty.BackupOnly.Count != 1 {
				t.Fatal(empty)
			}
			write(src+"archive.zip", "world")
			write(src+"new\nархив", "new")
			write(dst+"old", "obsolete")
			for _, dir := range []string{src, dst} {
				must(t, os.Mkdir(dir+"sub", 0700))
				write(dir+"sub/.hidden", "same")
				write(dir+"zero", "")
				must(t, os.Symlink(dir+"archive.zip", dir+"link"))
			}
			must(t, os.Chtimes(src+"zero", stamp.Add(time.Hour), stamp.Add(time.Hour)))
			got, err := compare()
			must(t, err)
			if got.Equal.Count != 2 || !reflect.DeepEqual(got.Changed, FileGroup{1, []string{"archive.zip"}}) || !reflect.DeepEqual(got.BackupOnly, FileGroup{1, []string{"old"}}) || !reflect.DeepEqual(got.SourceOnly, FileGroup{1, []string{"new\nархив"}}) {
				t.Fatal(got)
			}
			if scheduled && got.Generation != latest {
				t.Fatal(got)
			}
			check(src+"archive.zip", "world")
			check(dst+"archive.zip", "hello")
			check(dst+"old", "obsolete")
			check(dst+"zero", "")
			if _, err = os.Stat(dst + "new\nархив"); !os.IsNotExist(err) {
				t.Fatal("wrote destination")
			}
			if scheduled {
				must(t, os.Mkdir(base+"pending.incomplete", 0700))
				if _, err = compare(); !errors.Is(err, ErrLayout) {
					t.Fatal(err)
				}
			}
		})
	}
}

func TestComparisonSampleLimit(t *testing.T) {
	var group FileGroup
	for i := 0; i < 1000; i++ {
		group.add("test")
	}
	if group.Count != 1000 || len(group.Names) != 100 {
		t.Fatal(group.Count, len(group.Names))
	}
}

func TestCancelComparison(t *testing.T) {
	dir := t.TempDir()
	script := dir + "/transport"
	must(t, os.WriteFile(script, []byte("#!/bin/sh\nexec sleep 30\n"), 0700))
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	report, err := compareRoot(ctx, directory(t, t.TempDir()), Request{}, false, false, func() error { return nil }, func(run func(endpoint) error) error { return run(endpoint{shell: script, path: "192.0.2.1:/test/"}) })
	if !errors.Is(err, context.DeadlineExceeded) || !reflect.DeepEqual(report, Comparison{}) {
		t.Fatal(err, report)
	}
}
