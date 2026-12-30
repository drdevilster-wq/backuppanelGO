package smbsource

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

func TestPreviewShare(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	got, err := previewShare(ctx, root, "")
	if err != nil || len(got) != 0 {
		t.Fatal(got, err)
	}
	sub := filepath.Join(root, "sub")
	mkdir(t, sub)
	mkdir(t, filepath.Join(sub, ".folder"))
	write(t, filepath.Join(sub, ".folder", "nested"))
	write(t, filepath.Join(sub, ".скрытый файл"))
	link(t, "missing", filepath.Join(sub, "link"))
	got, err = previewShare(ctx, root, "sub")
	want := map[string]EntryKind{".folder": EntryDir, ".скрытый файл": EntryFile, "link": EntryLink}
	if err != nil || len(got) != 3 {
		t.Fatal(got, err)
	}
	for _, e := range got {
		if want[e.Name] != e.Kind {
			t.Fatal(e)
		}
	}
	for _, n := range []int{10, 41} {
		for i := 3; i < n; i++ {
			write(t, filepath.Join(sub, fmt.Sprintf("z%03d", 100-i)))
		}
		f, err := os.Open(sub)
		if err != nil {
			t.Fatal(err)
		}
		names, err := f.Readdirnames(10)
		f.Close()
		if err != nil {
			t.Fatal(err)
		}
		got, err := previewShare(ctx, root, "sub")
		if err != nil || len(got) != 10 {
			t.Fatal(got, err)
		}
		for i, e := range got {
			if e.Name != names[i] {
				t.Fatal(got, names)
			}
		}
	}
	for path, wantErr := range map[string]error{"absent": fs.ErrNotExist, "sub/link": errDirNotDirectory, "sub/.скрытый файл": errDirNotDirectory} {
		if got, err := previewShare(ctx, root, path); got != nil || !errors.Is(err, wantErr) {
			t.Fatal(path, got, err)
		}
	}
	t.Run("denied", func(t *testing.T) {
		closeForTest(t, sub)
		if got, err := previewShare(ctx, root, "sub"); got != nil || !errors.Is(err, errDirDenied) {
			t.Fatal(got, err)
		}
	})
}
