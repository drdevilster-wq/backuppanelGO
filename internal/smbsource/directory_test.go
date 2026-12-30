package smbsource

import (
	"context"
	"errors"
	"io/fs"
	"runtime"
	"strings"
	"testing"
)

// TestCheckSubdir refuses what is not one relative path, and takes the
// root itself and the names of any alphabet as they are.
func TestCheckSubdir(t *testing.T) {
	for _, test := range []struct {
		subdir string
		want   string // a piece of the reason, or "" for a valid path
	}{
		{"", ""},
		{"sub", ""},
		{"sub/dir", ""},
		{"sub with a space", ""},
		{".hidden/.also", ""},
		{"отчёт/2026", ""},
		{`a\b`, ""},
		{"a$b", ""},
		{strings.Repeat("s/", 2047) + "s", ""},
		{"/sub", "not relative"},
		{"sub/", "an empty component"},
		{"sub//dir", "an empty component"},
		{"./sub", ". as a component"},
		{"sub/.", ". as a component"},
		{"..", ".. as a component"},
		{"sub/../dir", ".. as a component"},
		{"sub\x00", "control character"},
		{"sub\x01dir", "control character"},
		{"sub\xff", "not valid UTF-8"},
		{strings.Repeat("s", MaxSubdirLen+1), "longer than"},
	} {
		err := checkSubdir(test.subdir)
		if test.want == "" {
			if err != nil {
				t.Errorf("checkSubdir(%q) = %v; want it to pass", test.subdir, err)
			}
			continue
		}
		if err == nil || !strings.Contains(err.Error(), test.want) {
			t.Errorf("checkSubdir(%q) = %v; want it to refuse %q", test.subdir, err, test.want)
		}
	}
}

// TestCheckDirectorySys runs the check over the fake host with a stub of
// the read: every decided outcome is of its own kind, the read is given
// the mount point of the operation, and the mount comes down whatever the
// outcome was.
func TestCheckDirectorySys(t *testing.T) {
	for _, test := range []struct {
		name    string
		empty   bool
		readErr error
		status  DirStatus
		ok      bool
	}{
		{"empty", true, nil, DirOK, true},
		{"has an entry", false, nil, DirOK, true},
		{"absent", false, fs.ErrNotExist, DirAbsent, false},
		{"not a directory", false, errDirNotDirectory, DirNotADirectory, false},
		{"denied", false, errDirDenied, DirDenied, false},
		{"error", false, errors.New("input/output error"), DirError, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			opt, f := testOptions(t)
			f.mountOnOK = true
			root := ""
			res, err := checkDirectorySys(context.Background(), testSource(), "sub/dir", opt, f,
				func(ctx context.Context, at, subdir string) (bool, error) {
					root = at
					if subdir != "sub/dir" {
						t.Errorf("the read was asked for %q; want sub/dir", subdir)
					}
					if _, mounted := f.mounts[at]; !mounted {
						t.Errorf("the share is not mounted at %q while it is read", at)
					}
					return test.empty, test.readErr
				})
			if err != nil {
				t.Fatalf("CheckDirectory = %v; want a result", err)
			}
			if res.Status != test.status || res.OK != test.ok || (test.status == DirOK && res.Empty != test.empty) {
				t.Errorf("result = %+v; want status %q, ok %v", res, test.status, test.ok)
			}
			if test.status != DirOK && res.Reason == "" {
				t.Errorf("result = %+v; want a reason", res)
			}
			if !strings.Contains(root, "op-") || !strings.HasSuffix(root, "mnt") {
				t.Errorf("the read was sent to %q; want the mount point of the operation", root)
			}
			nothingLeft(t, f, opt)
		})
	}

	// A context that ends during the read is an error of the check, told
	// from its outcomes, and the mount still comes down.
	opt, f := testOptions(t)
	f.mountOnOK = true
	res, err := checkDirectorySys(context.Background(), testSource(), "", opt, f,
		func(context.Context, string, string) (bool, error) { return false, context.Canceled })
	if !errors.Is(err, context.Canceled) || res.Status != "" {
		t.Errorf("check = (%+v, %v); want the cancellation as the error and no result", res, err)
	}
	nothingLeft(t, f, opt)
}

// TestCheckDirectoryInvalid refuses the path, the context and the source
// before anything is mounted, on every system.
func TestCheckDirectoryInvalid(t *testing.T) {
	if _, err := CheckDirectory(context.Background(), testSource(), "../etc"); err == nil || !strings.Contains(err.Error(), "..") {
		t.Errorf("CheckDirectory with .. = %v; want a refusal", err)
	}
	if _, err := CheckDirectory(context.Background(), Source{Host: "host", Login: "backupuser", Password: secret, Share: "reports"}, ""); err == nil {
		t.Errorf("CheckDirectory with a bad source = %v; want a refusal", err)
	}
	if _, err := CheckDirectory(nil, testSource(), ""); err == nil || err.Error() != "smbsource: nil context" {
		t.Errorf("CheckDirectory with a nil context = %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := CheckDirectory(ctx, testSource(), ""); !errors.Is(err, context.Canceled) {
		t.Errorf("CheckDirectory with a cancelled context = %v; want the cancellation", err)
	}
}

// TestCheckDirectoryHostStub takes the refusal of the host: the check
// mounts nothing where the layer refuses a mount.
func TestCheckDirectoryHostStub(t *testing.T) {
	if runtime.GOOS == "linux" {
		t.Skip("the Linux layer is exercised with temporary directories in directory_linux_test.go")
	}
	res, err := CheckDirectory(context.Background(), testSource(), "sub")
	if !errors.Is(err, ErrUnsupported) || res.Status != "" {
		t.Errorf("CheckDirectory = (%+v, %v); want ErrUnsupported and no result", res, err)
	}
}
