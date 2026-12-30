//go:build linux

package smbsource

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

// TestReadShareDirectory looks at one directory of a tree in a temporary
// directory: at most one entry is read, hidden ones counted, nothing is
// descended into, a link is never followed, and every refusal is of its
// own kind.
func TestReadShareDirectory(t *testing.T) {
	outside := t.TempDir()
	for _, test := range []struct {
		name    string
		layout  func(t *testing.T, root string)
		subdir  string
		empty   bool
		wantErr error
	}{
		{"the root is empty", nil, "", true, nil},
		{"the root holds a file", func(t *testing.T, root string) {
			write(t, filepath.Join(root, "keep.iso"))
		}, "", false, nil},
		{"the root holds a hidden file only", func(t *testing.T, root string) {
			write(t, filepath.Join(root, ".hidden"))
		}, "", false, nil},
		{"an empty subdirectory", func(t *testing.T, root string) {
			mkdir(t, filepath.Join(root, "sub"))
		}, "sub", true, nil},
		{"a subdirectory with a file", func(t *testing.T, root string) {
			mkdir(t, filepath.Join(root, "sub"))
			write(t, filepath.Join(root, "sub", "keep.iso"))
		}, "sub", false, nil},
		{"a deep subdirectory", func(t *testing.T, root string) {
			mkdir(t, filepath.Join(root, "a", "b", "c"))
			write(t, filepath.Join(root, "a", "b", "c", "keep.iso"))
		}, "a/b/c", false, nil},
		{"nothing of the name", nil, "sub", false, fs.ErrNotExist},
		{"a file of the name", func(t *testing.T, root string) {
			write(t, filepath.Join(root, "sub"))
		}, "sub", false, errDirNotDirectory},
		{"a link out of the share", func(t *testing.T, root string) {
			link(t, outside, filepath.Join(root, "out"))
		}, "out", false, errDirNotDirectory},
		{"a link into the share", func(t *testing.T, root string) {
			mkdir(t, filepath.Join(root, "sub"))
			link(t, root, filepath.Join(root, "towards"))
		}, "towards", false, errDirNotDirectory},
		{"a link in the middle", func(t *testing.T, root string) {
			mkdir(t, filepath.Join(root, "sub"))
			link(t, outside, filepath.Join(root, "sub", "deep"))
		}, "sub/deep", false, errDirNotDirectory},
		{"no permission to the subdirectory", func(t *testing.T, root string) {
			mkdir(t, filepath.Join(root, "sub"))
			write(t, filepath.Join(root, "sub", "keep.iso"))
			closeForTest(t, filepath.Join(root, "sub"))
		}, "sub", false, errDirDenied},
		{"no permission to a directory above", func(t *testing.T, root string) {
			mkdir(t, filepath.Join(root, "sub", "deep"))
			closeForTest(t, filepath.Join(root, "sub", "deep"))
		}, "sub/deep", false, errDirDenied},
		{"the root is gone", func(t *testing.T, root string) {
			os.Remove(root)
		}, "", false, fs.ErrNotExist},
		{"the root is a file", func(t *testing.T, root string) {
			os.Remove(root)
			write(t, root)
		}, "", false, errDirNotDirectory},
	} {
		t.Run(test.name, func(t *testing.T) {
			root := t.TempDir()
			if test.layout != nil {
				test.layout(t, root)
			}
			empty, err := readShareDirectory(context.Background(), root, test.subdir)
			if test.wantErr != nil {
				if !errors.Is(err, test.wantErr) {
					t.Fatalf("readShareDirectory(%q) = %v; want %v", test.subdir, err, test.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("readShareDirectory(%q) = %v", test.subdir, err)
			}
			if empty != test.empty {
				t.Errorf("readShareDirectory(%q) empty = %v; want %v", test.subdir, empty, test.empty)
			}
		})
	}
}

// TestReadShareDirectoryStops asks nothing once the context ended.
func TestReadShareDirectoryStops(t *testing.T) {
	root := t.TempDir()
	mkdir(t, filepath.Join(root, "sub"))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := readShareDirectory(ctx, root, ""); !errors.Is(err, context.Canceled) {
		t.Errorf("readShareDirectory = %v; want the cancellation", err)
	}
	if _, err := readShareDirectory(ctx, root, "sub"); !errors.Is(err, context.Canceled) {
		t.Errorf("readShareDirectory = %v; want the cancellation before the step", err)
	}
}

// closeForTest takes the permission to a directory away, and gives it back
// when the test is over; the superuser is refused nothing.
func closeForTest(t *testing.T, path string) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("the test does not arrange a refusal of permission for the superuser")
	}
	if err := os.Chmod(path, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(path, 0o700) })
}

// write makes an empty file, mkdir the directories of a path, and link a
// symbolic link, each failing the test when the host refuses it.
func write(t *testing.T, path string) {
	t.Helper()
	if err := os.WriteFile(path, nil, 0o644); err != nil {
		t.Fatal(err)
	}
}

func mkdir(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(path, 0o700); err != nil {
		t.Fatal(err)
	}
}

func link(t *testing.T, target, path string) {
	t.Helper()
	if err := os.Symlink(target, path); err != nil {
		t.Fatal(err)
	}
}

func TestSubdirectoryHandleReleased(t *testing.T) {
	root := t.TempDir()
	mkdir(t, filepath.Join(root, "sub"))
	count := func() int {
		entries, err := os.ReadDir("/proc/self/fd")
		if err != nil {
			t.Fatal(err)
		}
		return len(entries)
	}
	before := count()
	for i := 0; i < 16; i++ {
		if _, err := readShareDirectory(context.Background(), root, "sub"); err != nil {
			t.Fatal(err)
		}
	}
	if after := count(); after > before {
		t.Fatalf("open descriptors: %d -> %d", before, after)
	}
}
