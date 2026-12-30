//go:build linux

package smbsource

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// The Linux layer is exercised with a stand-in for mount.cifs: a script
// that records what it was given and ends as the test tells it. It never
// mounts anything: a real mount needs root, cifs and a server, and the
// success of a mount is the fake host's to tell (fake_test.go). What runs
// here is everything around the helper: the protected base directory, the
// directories of the operation, the credentials file as the helper sees
// it, the arguments and the environment of the helper, its timeout, and
// the cleanup of what was made.

const stubScript = `#!/bin/sh
# A stand-in for mount.cifs: it records its arguments, its environment and
# the credentials file, checks the layout it was given, and ends as told.
record=RECORD
printf '%s\n' "$@" > "$record/args"
tr '\000' '\n' < /proc/$$/environ | LC_ALL=C sort > "$record/env"
cred=
for a in "$@"; do
	case $a in *,credentials=*) cred=${a##*,credentials=} ;; esac
done
if [ -n "$cred" ]; then
	{
		printf 'mode=%s\n' "$(stat -c %a "$cred")"
		printf 'inside=%s\n' "$(case $cred in "$2"/*) echo yes ;; *) echo no ;; esac)"
		ls -A "$(dirname "$cred")"
	} > "$record/cred"
	cat "$cred" > "$record/cred.content"
fi
[ ! -e "$record/sleep" ] || exec sleep 120
if [ -e "$record/stderr" ]; then cat "$record/stderr" >&2 ; fi
if [ -e "$record/exit" ]; then exit "$(cat "$record/exit")" ; fi
exit 0
`

// stub is a stand-in for mount.cifs under a temporary directory, with the
// options of the host around it. tell ends it as told: with a status, with
// stderr, or after a sleep.
func stub(t *testing.T) (Options, system, func(status int, stderr string)) {
	t.Helper()
	dir := t.TempDir()
	helper := filepath.Join(dir, "mount.cifs")
	if err := os.WriteFile(helper, []byte(strings.ReplaceAll(stubScript, "RECORD", dir)), 0o755); err != nil {
		t.Fatal(err)
	}
	base := filepath.Join(dir, "run", "backup-panel", "smb")
	opt := Options{Base: base, MountInfo: "/proc/self/mountinfo", MountCIFS: helper, MountTimeout: 10 * time.Second, CleanupTimeout: 10 * time.Second}
	sys, err := hostSystem(opt)
	if err != nil {
		t.Fatal(err)
	}
	tell := func(status int, stderr string) {
		if status >= 0 {
			if err := os.WriteFile(filepath.Join(dir, "exit"), []byte(fmt.Sprint(status)+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		if stderr != "" {
			if err := os.WriteFile(filepath.Join(dir, "stderr"), []byte(stderr), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	return opt, sys, tell
}

func record(t *testing.T, opt Options, name string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(filepath.Dir(opt.MountCIFS), name))
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return ""
		}
		t.Fatal(err)
	}
	return string(raw)
}

// baseIsProtected is that the base directory is there, is the service
// user's, and lets the service user alone in.
func baseIsProtected(t *testing.T, opt Options) {
	t.Helper()
	info, err := os.Stat(opt.Base)
	if err != nil {
		t.Fatalf("the base directory %s is not there: %v", opt.Base, err)
	}
	if status, ok := info.Sys().(*syscall.Stat_t); !ok || int(status.Uid) != os.Geteuid() {
		t.Errorf("the base directory is not the service user's")
	}
	if info.Mode().Perm() != 0o700 {
		t.Errorf("the base directory has mode %04o; want 0700", info.Mode().Perm())
	}
	entries, err := os.ReadDir(opt.Base)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		names := make([]string, len(entries))
		for i, entry := range entries {
			names[i] = entry.Name()
		}
		t.Errorf("the base directory holds %v after the operation; want nothing", names)
	}
}

// skipSymlinkedTemp skips the test when the temporary directory itself is
// reached through a symbolic link: the layer refuses such a path.
func skipSymlinkedTemp(t *testing.T, err error) {
	t.Helper()
	if err != nil && strings.Contains(err.Error(), "too many levels of symbolic links") {
		t.Skipf("the temporary directory is reached through a symbolic link: %v", err)
	}
}

// TestLinuxStubHelperFails is a mount.cifs that refuses the account: the
// helper sees the credentials file as it must be, the directory of the
// operation is gone afterwards, and the base directory is protected.
func TestLinuxStubHelperFails(t *testing.T) {
	opt, sys, tell := stub(t)
	tell(13, "mount error(13): Permission denied\nRefer to the mount.cifs(8) manual page (e.g. man mount.cifs) and kernel log messages (dmesg)\n")
	_, err := openWith(context.Background(), testSource(), opt, sys)
	skipSymlinkedTemp(t, err)
	failure(t, err, KindAuthorization, "the server did not accept")

	args := strings.Split(strings.TrimSuffix(record(t, opt, "args"), "\n"), "\n")
	if len(args) != 5 || args[0] != "//192.168.0.234/reports" || !strings.HasSuffix(args[1], "/mnt") || args[2] != "-n" || args[3] != "-o" {
		t.Fatalf("the helper was called with %q", args)
	}
	point := args[1]
	if !strings.HasPrefix(point, opt.Base+"/op-") || !strings.HasSuffix(args[4], ",credentials="+filepath.Join(filepath.Dir(point), credName)) {
		t.Errorf("the helper was called with %q under the base %s", args, opt.Base)
	}
	for _, arg := range args {
		if strings.Contains(arg, secret) || strings.Contains(arg, "backupuser") {
			t.Errorf("an argument carries the login or the password: %q", arg)
		}
	}

	env := strings.Split(strings.TrimSuffix(record(t, opt, "env"), "\n"), "\n")
	if len(env) != 2 || env[0] != "LC_ALL=C" || !strings.HasPrefix(env[1], "PATH=") {
		t.Errorf("the environment of the helper = %q; want LC_ALL and PATH alone", env)
	}

	cred := record(t, opt, "cred")
	if want := "mode=600\ninside=no\ncred\nmnt\n"; cred != want {
		t.Errorf("the helper saw %q; want %q", cred, want)
	}
	if content := record(t, opt, "cred.content"); content != "username=backupuser\npassword="+secret+"\n" {
		t.Errorf("the credentials file held %q", content)
	}

	baseIsProtected(t, opt)
}

// TestLinuxStubHelperSucceedsWithoutMount is a mount.cifs that ends well
// and mounted nothing: the verification fails, and what was made is gone.
func TestLinuxStubHelperSucceedsWithoutMount(t *testing.T) {
	opt, sys, _ := stub(t)
	_, err := openWith(context.Background(), testSource(), opt, sys)
	skipSymlinkedTemp(t, err)
	failure(t, err, KindHost, "mounted, but the verification failed: 0 filesystems are mounted")
	baseIsProtected(t, opt)
	if record(t, opt, "cred") == "" {
		t.Error("the helper was not given a credentials file")
	}
}

// TestLinuxStubHelperHangs is a mount.cifs that does not end: it is killed
// at the mount timeout, and what was made is gone.
func TestLinuxStubHelperHangs(t *testing.T) {
	opt, sys, _ := stub(t)
	opt.MountTimeout = time.Second
	if err := os.WriteFile(filepath.Join(filepath.Dir(opt.MountCIFS), "sleep"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	begin := time.Now()
	_, err := openWith(context.Background(), testSource(), opt, sys)
	skipSymlinkedTemp(t, err)
	if elapsed := time.Since(begin); elapsed > 8*time.Second {
		t.Errorf("the mount timeout did not bound the helper: %v", elapsed)
	}
	failure(t, err, KindTimeout, "did not finish in time")
	baseIsProtected(t, opt)
}

// TestLinuxHelperMissing is a host without mount.cifs: nothing is made.
func TestLinuxHelperMissing(t *testing.T) {
	opt := Options{Base: filepath.Join(t.TempDir(), "run", "backup-panel", "smb"), MountInfo: "/proc/self/mountinfo", MountCIFS: filepath.Join(t.TempDir(), "no-such-mount.cifs")}
	sys, _ := hostSystem(opt)
	_, err := openWith(context.Background(), testSource(), opt, sys)
	failure(t, err, KindUtility, "not found in PATH")
	if _, err := os.Stat(opt.Base); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the base directory was made for a missing helper: %v", err)
	}
}

// TestLinuxBaseIsProtected is a base directory that others may enter, that
// is not the service user's own when it can be told, or that is reached
// through a symbolic link or a file: nothing is made below it.
func TestLinuxBaseIsProtected(t *testing.T) {
	for _, test := range []struct {
		name    string
		arrange func(base string) (string, error)
		want    string
	}{
		{"world-readable", func(base string) (string, error) {
			return base, os.MkdirAll(base, 0o755)
		}, "must be 0700"},
		{"a symbolic link", func(base string) (string, error) {
			real := base + "-real"
			if err := os.MkdirAll(real, 0o700); err != nil {
				return "", err
			}
			return base, os.Symlink(real, base)
		}, "symbolic link"},
		{"a file in the way", func(base string) (string, error) {
			if err := os.MkdirAll(filepath.Dir(base), 0o700); err != nil {
				return "", err
			}
			return base, os.WriteFile(base, nil, 0o600)
		}, "not a directory"},
	} {
		t.Run(test.name, func(t *testing.T) {
			opt := Options{Base: filepath.Join(t.TempDir(), "run", "backup-panel", "smb"), MountInfo: "/proc/self/mountinfo", MountCIFS: "/bin/true"}
			sys, _ := hostSystem(opt)
			base, err := test.arrange(opt.Base)
			if err != nil {
				t.Fatal(err)
			}
			_, err = openWith(context.Background(), testSource(), opt, sys)
			skipSymlinkedTemp(t, err)
			if !strings.Contains(err.Error(), test.want) || !strings.Contains(err.Error(), base) {
				t.Errorf("error = %v; want it to say %q about %s", err, test.want, base)
			}
			if entries, _ := os.ReadDir(base); len(entries) != 0 {
				t.Errorf("something was made below %s", base)
			}
		})
	}
}

// TestLinuxDirectoryOperations is the layer under the directories: every
// step goes through a descriptor, a link is never followed, a name is made
// exactly once with exactly the permission bits asked for, and an empty
// directory alone is removed.
func TestLinuxDirectoryOperations(t *testing.T) {
	sys := linuxSystem{}
	base := filepath.Join(t.TempDir(), "run", "backup-panel", "smb")
	opened, err := sys.openBase(base)
	if err != nil {
		skipSymlinkedTemp(t, err)
		t.Fatal(err)
	}
	defer opened.close()
	if info, err := os.Stat(base); err != nil || info.Mode().Perm() != 0o700 {
		t.Errorf("the base directory has mode %v, %v; want 0700", info, err)
	}

	// A umask that would take bits away: the files keep exactly their mode.
	oldUmask := syscall.Umask(0o277)
	defer syscall.Umask(oldUmask)
	first, err := opened.makeDirectory("first", 0o700)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := opened.makeDirectory("first", 0o700); !errors.Is(err, fs.ErrExist) {
		t.Errorf("a second directory of the same name = %v; want fs.ErrExist", err)
	}
	if info, err := os.Stat(filepath.Join(base, "first")); err != nil || info.Mode().Perm() != 0o700 {
		t.Errorf("the directory has mode %v, %v; want 0700 whatever the umask", info, err)
	}
	if err := opened.writeFile("cred", []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := opened.writeFile("cred", []byte("x"), 0o600); !errors.Is(err, fs.ErrExist) {
		t.Errorf("a second file of the same name = %v; want fs.ErrExist", err)
	}
	if info, err := os.Stat(filepath.Join(base, "cred")); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("the file has mode %v, %v; want 0600 whatever the umask", info, err)
	}
	if names, _ := opened.entries(); strings.Join(names, ",") != "cred,first" {
		t.Errorf("entries = %q", names)
	}
	id, err := opened.identity()
	if err != nil || id == "" {
		t.Errorf("the directory has no identity: %q, %v", id, err)
	}
	if firstID, _ := first.identity(); firstID == id || firstID == "" {
		t.Error("two directories have one identity, or none")
	}
	if device, _ := opened.device(); device == "" {
		t.Error("the directory has no device")
	}

	// A symbolic link is never followed.
	if err := os.Symlink(base, filepath.Join(base, "first", "link")); err != nil {
		t.Fatal(err)
	}
	if _, err := first.directory("link"); err == nil {
		t.Error("a link was opened as a directory")
	} else if !errors.Is(err, syscall.ELOOP) {
		t.Errorf("a link = %v; want ELOOP", err)
	}
	if _, err := opened.directory("cred"); !errors.Is(err, syscall.ENOTDIR) {
		t.Errorf("a file = %v; want ENOTDIR", err)
	}

	if err := opened.removeDirectory("first"); err == nil {
		t.Error("a directory that is not empty was removed")
	}
	if err := opened.remove("cred"); err != nil {
		t.Fatal(err)
	}
	if err := opened.remove("cred"); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("a second removal = %v; want fs.ErrNotExist", err)
	}
	if err := first.remove("link"); err != nil {
		t.Fatal(err)
	}
	first.close()
	if err := opened.removeDirectory("first"); err != nil {
		t.Errorf("an empty directory was not removed: %v", err)
	}
	if names, _ := opened.entries(); len(names) != 0 {
		t.Errorf("entries = %q; want none", names)
	}
	if err := opened.close(); err != nil {
		t.Error(err)
	}
	if err := opened.close(); err != nil {
		t.Errorf("a second close = %v; want nil", err)
	}
}

// TestLinuxUnmountRefusesWhatIsNotAMount is umount(2) by name: a directory
// that is not a mount point is refused, and nothing is detached.
func TestLinuxUnmountRefusesWhatIsNotAMount(t *testing.T) {
	dir := t.TempDir()
	if err := (linuxSystem{}).unmount(dir); err == nil {
		t.Fatal("a plain directory was unmounted")
	} else if errors.Is(err, errMountBusy) {
		t.Errorf("a plain directory = %v; want any error but busy", err)
	}
	if _, err := os.Stat(dir); err != nil {
		t.Errorf("the directory is gone after a refused unmount: %v", err)
	}
}
