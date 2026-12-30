package smbsource

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// secret is the password of the test source: whatever the panel writes
// anywhere must not carry it.
const secret = "p@ss w,rd'\"Пароль$"

func testSource() Source {
	return Source{Host: "192.168.0.234", Login: "backupuser", Password: secret, Share: "reports"}
}

// testOptions are the options of a test: the directories of the fake host
// under a temporary directory, a mount table of the fake, and short limits.
func testOptions(t *testing.T) (Options, *fakeSystem) {
	t.Helper()
	base := filepath.Join(t.TempDir(), "run", "backup-panel", "smb")
	opt := Options{Base: base, MountInfo: "mountinfo", MountCIFS: "mount.cifs", MountTimeout: 5 * time.Second, CleanupTimeout: 5 * time.Second}
	return opt, newFake(base)
}

// names are the entries of a directory of the fake host.
func names(node *fakeNode) []string {
	var found []string
	for name := range node.children {
		found = append(found, name)
	}
	return found
}

// baseHolds is what the base directory of the fake host holds.
func baseHolds(f *fakeSystem, opt Options) []string {
	base := f.nodeAt(opt.Base)
	if base == nil {
		return []string{"<no base directory>"}
	}
	return names(base)
}

// nothingLeft is what the host must look like after an operation that took
// everything down: no mount, no directory under the base, no descriptor.
func nothingLeft(t *testing.T, f *fakeSystem, opt Options) {
	t.Helper()
	if len(f.mounts) != 0 {
		t.Errorf("mounts are left: %v", f.mounts)
	}
	if held := baseHolds(f, opt); len(held) != 0 {
		t.Errorf("the base directory holds %v after the operation; want nothing", held)
	}
	if f.open != 0 {
		t.Errorf("%d directories are still open", f.open)
	}
}

// expectLog is the order of what the operation did, each step by the
// prefix of its record.
func expectLog(t *testing.T, f *fakeSystem, want ...string) {
	t.Helper()
	if len(f.log) != len(want) {
		t.Fatalf("log = %q; want %d steps %q", f.log, len(want), want)
	}
	for i, step := range f.log {
		if !strings.HasPrefix(step, want[i]) {
			t.Errorf("step %d = %q; want it to start with %q (log %q)", i, step, want[i], f.log)
		}
	}
}

// failure is the error as a *Failure with the kind and the reason, without
// the password, or a fatal test.
func failure(t *testing.T, err error, kind Kind, reason string) *Failure {
	t.Helper()
	var got *Failure
	if !errors.As(err, &got) {
		t.Fatalf("error = %v; want a *Failure", err)
	}
	if got.Kind != kind {
		t.Errorf("kind = %q; want %q (error %v)", got.Kind, kind, err)
	}
	if !strings.Contains(got.Reason, reason) {
		t.Errorf("reason = %q; want it to say %q", got.Reason, reason)
	}
	if strings.Contains(err.Error(), secret) {
		t.Errorf("the password is in the error: %v", err)
	}
	return got
}

// noSecret is that neither the arguments nor the environment of a mount.cifs
// call carry the password.
func noSecret(t *testing.T, runs []fakeRun) {
	t.Helper()
	for _, run := range runs {
		for _, text := range append(append([]string{}, run.args...), run.env...) {
			if strings.Contains(text, secret) {
				t.Errorf("an argument or a variable carries the password: %q", text)
			}
		}
	}
}

// leftIs is that the failure names exactly these paths as what stays.
func leftIs(t *testing.T, got *Failure, want ...string) {
	t.Helper()
	if strings.Join(got.Left, "\n") != strings.Join(want, "\n") {
		t.Errorf("left = %q; want %q", got.Left, want)
	}
}

func TestOperationName(t *testing.T) {
	first, err := operationName()
	if err != nil {
		t.Fatal(err)
	}
	second, _ := operationName()
	if !strings.HasPrefix(first, "op-") || len(first) != len("op-")+2*operationRandom {
		t.Errorf("name = %q", first)
	}
	if first == second {
		t.Errorf("two names are the same: %q", first)
	}
	for _, c := range first[len("op-"):] {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			t.Errorf("name = %q; want hexadecimal", first)
		}
	}
}

// TestOpenMountsAndCloses is the whole life of one session over the fake
// host: the directories of the operation, the credentials file next to the
// mount point, mount.cifs without a secret in its arguments or its
// environment, the credentials file gone before the session is handed
// over, and everything taken down by Close in the right order.
func TestOpenMountsAndCloses(t *testing.T) {
	opt, f := testOptions(t)
	f.mountOnOK = true
	session, err := openWith(context.Background(), testSource(), opt, f)
	if err != nil {
		t.Fatal(err)
	}
	point := session.Path()
	opPath := filepath.Dir(point)
	if filepath.Base(point) != "mnt" || filepath.Dir(opPath) != opt.Base || !strings.HasPrefix(filepath.Base(opPath), "op-") {
		t.Errorf("path = %q", point)
	}
	if session.Source() != "backupuser@192.168.0.234/reports" {
		t.Errorf("source = %q", session.Source())
	}
	mount, mounted := f.mounts[point]
	if !mounted || mount.source != "//192.168.0.234/reports" || mount.id == "" {
		t.Fatalf("the mount is not at %s: %v", point, f.mounts)
	}
	if node := f.nodeAt(point); node.device != mount.device {
		t.Errorf("the mount point shows device %s, the mount is on %s", node.device, mount.device)
	}
	if op := f.nodeAt(opPath); op == nil || len(op.children) != 1 || op.children[mountPointName] == nil {
		t.Fatalf("the directory of the operation holds %v; want the mount point alone", names(op))
	}
	if len(f.runs) != 1 {
		t.Fatalf("%d calls of mount.cifs; want 1", len(f.runs))
	}
	noSecret(t, f.runs)
	run := f.runs[0]
	if run.path != "/sbin/mount.cifs" || run.args[0] != "//192.168.0.234/reports" || run.args[1] != point {
		t.Errorf("mount.cifs was called as %q %q", run.path, run.args)
	}
	if !strings.HasSuffix(run.args[len(run.args)-1], "credentials="+filepath.Join(opPath, credName)) {
		t.Errorf("the credentials file is not next to the mount point: %q", run.args)
	}
	if strings.HasPrefix(filepath.Join(opPath, credName), point+string(filepath.Separator)) {
		t.Error("the credentials file lies inside the mount point")
	}
	if f.open != 1 {
		t.Errorf("%d directories are open while the session lives; want 1, the base", f.open)
	}

	if err := session.Close(); err != nil {
		t.Fatalf("Close = %v", err)
	}
	if err := session.Close(); err != nil {
		t.Errorf("a second Close = %v; want nil again", err)
	}
	nothingLeft(t, f, opt)
	if len(f.unmounts) != 1 || f.unmounts[0] != point {
		t.Errorf("unmounts = %q; want %s once", f.unmounts, point)
	}
	expectLog(t, f, "base", "mkdir:op-", "mkdir:mnt", "write:cred", "run", "remove:cred", "table",
		"table", "unmount", "table", "rmdir:mnt", "rmdir:op-")
}

// TestCredentialsDuringMount is the credentials file as mount.cifs sees it:
// next to the mount point, never inside it, mode 0600, the login and the
// password alone, and the mount point an empty directory.
func TestCredentialsDuringMount(t *testing.T) {
	opt, f := testOptions(t)
	seen := ""
	f.runHook = func(ctx context.Context, f *fakeSystem, args []string) (utilityOutput, error) {
		point := args[1]
		cred := args[len(args)-1][len("port=445,vers=3,ro,nosuid,nodev,noexec,nosharesock,credentials="):]
		if filepath.Dir(cred) != filepath.Dir(point) || filepath.Base(cred) != credName {
			t.Errorf("credentials = %q for the mount point %q", cred, point)
		}
		node := f.nodeAt(cred)
		if node == nil {
			t.Fatalf("there is no credentials file at %q during the mount", cred)
		}
		if node.mode.Perm() != 0o600 {
			t.Errorf("the credentials file has mode %04o; want 0600", node.mode.Perm())
		}
		seen = node.data
		if mpt := f.nodeAt(point); mpt == nil || !mpt.dir || len(mpt.children) != 0 {
			t.Errorf("the mount point %q is not an empty directory during the mount", point)
		}
		f.mountAt(point, args[0])
		return utilityOutput{}, nil
	}
	session, err := openWith(context.Background(), testSource(), opt, f)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	if seen != "username=backupuser\npassword="+secret+"\n" {
		t.Errorf("the credentials file holds %q", seen)
	}
}

// TestOpenRefusesBeforeAnything is what is refused before the host is
// touched.
func TestOpenRefusesBeforeAnything(t *testing.T) {
	src := testSource()
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	for _, test := range []struct {
		name   string
		ctx    context.Context
		src    Source
		opt    func(Options) Options
		fake   func(*fakeSystem)
		want   string
		wantIs error
	}{
		{"a nil context", nil, src, nil, nil, "smbsource: nil context", nil},
		{"a context that ended", cancelled, src, nil, nil, "context canceled", context.Canceled},
		{"an invalid host", context.Background(), Source{Host: "host", Login: "u", Password: "p", Share: "s"}, nil, nil, "not an IPv4 address", nil},
		{"an invalid login", context.Background(), Source{Host: src.Host, Login: "a@b", Password: "p", Share: "s"}, nil, nil, "the login carries", nil},
		{"an invalid password", context.Background(), Source{Host: src.Host, Login: "u", Password: "p\n", Share: "s"}, nil, nil, "the password contains", nil},
		{"an invalid share", context.Background(), Source{Host: src.Host, Login: "u", Password: "p", Share: "a/b"}, nil, nil, "the share name carries", nil},
		{"a relative base directory", context.Background(), src, func(Options) Options {
			return Options{Base: "relative/run", MountInfo: "mountinfo", MountCIFS: "mount.cifs"}
		}, nil, "not an absolute, clean directory path", nil},
		{"a base directory with a comma", context.Background(), src, func(Options) Options {
			return Options{Base: filepath.Join(t.TempDir(), "a,b"), MountInfo: "mountinfo", MountCIFS: "mount.cifs"}
		}, nil, "carries a comma", nil},
		{"not Linux", context.Background(), src, nil, func(f *fakeSystem) { f.unsupported = true }, "available on Linux only", ErrUnsupported},
		{"no mount.cifs", context.Background(), src, nil, func(f *fakeSystem) { f.helperPath = "" }, "mount.cifs not found in PATH", nil},
	} {
		t.Run(test.name, func(t *testing.T) {
			opt, f := testOptions(t)
			if test.opt != nil {
				opt = test.opt(opt)
			}
			if test.fake != nil {
				test.fake(f)
			}
			session, err := openWith(test.ctx, test.src, opt, f)
			if session != nil || err == nil {
				t.Fatalf("session, error = %v, %v; want no session and an error", session, err)
			}
			if test.wantIs != nil {
				if !errors.Is(err, test.wantIs) {
					t.Errorf("error = %v; want %v", err, test.wantIs)
				}
			} else if !strings.Contains(err.Error(), test.want) {
				t.Errorf("error = %v; want it to say %q", err, test.want)
			}
			if len(f.log) != 0 || f.nodeAt(opt.Base) != nil {
				t.Errorf("the host was touched: %q", f.log)
			}
		})
	}
}

// TestOpenMountFails is every class of a mount.cifs failure: the kind and
// the reason, nothing left behind, no mount, and no secret anywhere.
func TestOpenMountFails(t *testing.T) {
	for _, test := range []struct {
		name   string
		out    utilityOutput
		kind   Kind
		reason string
	}{
		{"authorization refused", utilityOutput{Status: 13, Stderr: "mount error(13): Permission denied\nRefer to the mount.cifs(8) manual page (e.g. man mount.cifs) and kernel log messages (dmesg)\n"},
			KindAuthorization, "the server did not accept the login, the password or the share"},
		{"the account is unknown", utilityOutput{Status: 1, Stderr: "Permission denied - bad username or password\n"},
			KindAuthorization, "the server did not accept the login, the password or the share"},
		{"no such share", utilityOutput{Status: 2, Stderr: "mount error(2): No such file or directory\nRefer to the mount.cifs(8) manual page (e.g. man mount.cifs)\n"},
			KindNotFound, "the server has no share of that name"},
		{"the host is down", utilityOutput{Status: 112, Stderr: "mount error(112): Host is down\n"},
			KindUnreachable, "the server cannot be reached on port 445"},
		{"timed out", utilityOutput{Status: 110, Stderr: "mount error(110): Connection timed out\n"},
			KindUnreachable, "the server cannot be reached on port 445"},
		{"SMB 2 only", utilityOutput{Status: 38, Stderr: "mount error(38): Function not implemented\n"},
			KindVersion, "the server does not speak SMB 3.0 or later"},
		{"no cifs module", utilityOutput{Status: 19, Stderr: "mount error(19): No such device\n"},
			KindHost, "the cifs module is missing"},
		{"not root", utilityOutput{Status: 1, Stderr: "mount.cifs: only root can mount //192.168.0.234/reports on /run/backup-panel/smb/op-x/mnt\n"},
			KindHost, "not allowed to mount"},
		{"killed by a signal", utilityOutput{Status: -1, Stderr: "mount error"},
			KindUtility, "terminated by a signal"},
		{"anything else", utilityOutput{Status: 255, Stderr: "mount error(5): Input/output error\n"},
			KindUtility, "status 255"},
	} {
		t.Run(test.name, func(t *testing.T) {
			opt, f := testOptions(t)
			f.out = test.out
			_, err := openWith(context.Background(), testSource(), opt, f)
			got := failure(t, err, test.kind, test.reason)
			if len(got.Left) != 0 {
				t.Errorf("something is left: %v", got.Left)
			}
			nothingLeft(t, f, opt)
			if len(f.unmounts) != 0 {
				t.Errorf("something was unmounted: %q", f.unmounts)
			}
			noSecret(t, f.runs)
			expectLog(t, f, "base", "mkdir:op-", "mkdir:mnt", "write:cred", "run", "remove:cred", "table", "rmdir:mnt", "rmdir:op-")
		})
	}
}

// TestOpenMountFailsWithPasswordEchoed is a mount.cifs that echoes the
// password: the reason does not.
func TestOpenMountFailsWithPasswordEchoed(t *testing.T) {
	opt, f := testOptions(t)
	f.out = utilityOutput{Status: 255, Stderr: "options: username=backupuser,password=" + secret + "\nmount error(13): Permission denied"}
	_, err := openWith(context.Background(), testSource(), opt, f)
	failure(t, err, KindAuthorization, "the server did not accept")
}

// TestOpenVerificationFailsAfterMount is a mount.cifs that ended well and
// a mount that is not what was asked for. A mount of another service, or
// one that is not the root of the share, is not proven to be the one the
// operation made: it is left where it is and reported. Every other mount
// is the one the operation made, and it is taken down again before the
// failure is returned.
func TestOpenVerificationFailsAfterMount(t *testing.T) {
	for _, test := range []struct {
		name   string
		shape  func(mount *fakeMount)
		fake   func(f *fakeSystem)
		reason string
		kept   bool
	}{
		{"read-write", func(m *fakeMount) {
			m.options, m.super = "rw,nosuid,nodev,noexec,relatime", "rw,vers=3.1.1,cache=strict"
		}, nil, "mounted without ro", false},
		{"without nodev", func(m *fakeMount) { m.options = "ro,nosuid,noexec,relatime" }, nil, "mounted without nodev", false},
		{"SMB 2.1", func(m *fakeMount) { m.super = "ro,vers=2.1,cache=strict" }, nil, "SMB 3.0 or later", false},
		{"no version", func(m *fakeMount) { m.super = "ro,cache=strict" }, nil, "SMB 3.0 or later", false},
		{"another share", func(m *fakeMount) { m.source = "//192.168.0.234/other" }, nil, "expected cifs //192.168.0.234/reports", true},
		{"a bind mount", func(m *fakeMount) { m.root = "/sub" }, nil, "with root /sub; expected cifs", true},
		{"the mount point is hidden", nil, func(f *fakeSystem) { f.noDevice = true }, "the mount point is seen on device", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			opt, f := testOptions(t)
			f.mountOnOK = true
			if test.shape != nil {
				f.shape = test.shape
			}
			if test.fake != nil {
				test.fake(f)
			}
			session, err := openWith(context.Background(), testSource(), opt, f)
			if session != nil {
				t.Fatal("a session was handed over")
			}
			got := failure(t, err, KindHost, "mounted, but the verification failed")
			if !strings.Contains(got.Reason, test.reason) {
				t.Errorf("reason = %q; want it to say %q", got.Reason, test.reason)
			}
			if test.kept {
				if len(f.unmounts) != 0 || len(f.mounts) != 1 || len(baseHolds(f, opt)) != 1 || len(got.Left) != 2 {
					t.Errorf("unmounts = %q, mounts = %v, base = %v, left = %q; want a mount that is not proven to be the one of the operation kept", f.unmounts, f.mounts, baseHolds(f, opt), got.Left)
				}
			} else {
				if len(got.Left) != 0 || len(f.unmounts) != 1 {
					t.Errorf("unmounts = %q, left = %q; want the mount of the operation taken down and nothing left", f.unmounts, got.Left)
				}
				nothingLeft(t, f, opt)
			}
			noSecret(t, f.runs)
		})
	}
}

// TestOpenVerificationFailsKeepsForeign is a mount at the mount point that
// the operation did not make, or one the table lists twice: it is left
// where it is and reported.
func TestOpenVerificationFailsKeepsForeign(t *testing.T) {
	for _, test := range []struct {
		name    string
		arrange func(f *fakeSystem, args []string)
		reason  string
	}{
		{"another filesystem", func(f *fakeSystem, args []string) {
			mount := f.mountAt(args[1], "//192.168.0.234/other")
			mount.fstype = "nfs"
		}, "shows nfs //192.168.0.234/other"},
		{"listed twice", func(f *fakeSystem, args []string) {
			f.mountAt(args[1], args[0])
			f.duplicate, f.duplicateAt = true, args[1]
		}, "2 filesystems are mounted"},
	} {
		t.Run(test.name, func(t *testing.T) {
			opt, f := testOptions(t)
			point := ""
			f.runHook = func(ctx context.Context, f *fakeSystem, args []string) (utilityOutput, error) {
				point = args[1]
				test.arrange(f, args)
				return utilityOutput{}, nil
			}
			_, err := openWith(context.Background(), testSource(), opt, f)
			got := failure(t, err, KindHost, "mounted, but the verification failed")
			if !strings.Contains(got.Reason, test.reason) {
				t.Errorf("reason = %q; want it to say %q", got.Reason, test.reason)
			}
			if len(f.unmounts) != 0 {
				t.Errorf("a mount the operation did not make was unmounted: %q", f.unmounts)
			}
			if len(got.Left) != 2 || !strings.HasPrefix(got.Left[0], point+": kept, ") || !strings.HasPrefix(got.Left[1], filepath.Dir(point)+": kept, it holds the mount point") {
				t.Errorf("left = %q", got.Left)
			}
			if len(f.mounts) != 1 || len(baseHolds(f, opt)) != 1 || f.open != 0 {
				t.Errorf("mounts = %v, base = %v, open = %d; want the mount kept and every descriptor closed", f.mounts, baseHolds(f, opt), f.open)
			}
		})
	}
}

// TestOpenVerificationCannotReadTable is a mount whose table cannot be
// read afterwards: nothing is removed.
func TestOpenVerificationCannotReadTable(t *testing.T) {
	opt, f := testOptions(t)
	f.mountOnOK = true
	f.runHook = func(ctx context.Context, f *fakeSystem, args []string) (utilityOutput, error) {
		f.mountAt(args[1], args[0])
		f.tableErr = errors.New("boom")
		return utilityOutput{}, nil
	}
	_, err := openWith(context.Background(), testSource(), opt, f)
	got := failure(t, err, KindHost, "mounted, but the mount table cannot be read: boom")
	if len(got.Left) != 2 || !strings.Contains(got.Left[0], "the mount table cannot be read: boom") {
		t.Errorf("left = %q", got.Left)
	}
	if len(f.mounts) != 1 || len(f.unmounts) != 0 || f.open != 0 {
		t.Errorf("mounts = %v, unmounts = %q, open = %d; want the mount kept, nothing unmounted, every descriptor closed", f.mounts, f.unmounts, f.open)
	}
}

// TestOpenCancelledDuringMount is a cancellation while mount.cifs runs,
// after the mount was made: the mount is taken down, and the error is the
// context's.
func TestOpenCancelledDuringMount(t *testing.T) {
	opt, f := testOptions(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	started := make(chan struct{})
	f.runHook = func(ctx context.Context, f *fakeSystem, args []string) (utilityOutput, error) {
		f.mountAt(args[1], args[0])
		close(started)
		<-ctx.Done()
		return utilityOutput{}, ctx.Err()
	}
	go func() {
		<-started
		cancel()
	}()
	_, err := openWith(ctx, testSource(), opt, f)
	got := failure(t, err, KindCancelled, "the operation was cancelled")
	if !errors.Is(err, context.Canceled) || !errors.Is(got, context.Canceled) {
		t.Errorf("error = %v; want it to wrap the cancellation", err)
	}
	nothingLeft(t, f, opt)
	if len(f.unmounts) != 1 {
		t.Errorf("the mount made before the cancellation stays: %q", f.unmounts)
	}
	expectLog(t, f, "base", "mkdir:op-", "mkdir:mnt", "write:cred", "run", "remove:cred", "table", "unmount", "table", "rmdir:mnt", "rmdir:op-")
}

// TestOpenMountTimeout is a mount.cifs that does not end: it is killed at
// the mount timeout, and what it may have mounted is taken down.
func TestOpenMountTimeout(t *testing.T) {
	opt, f := testOptions(t)
	opt.MountTimeout = 50 * time.Millisecond
	f.runHook = func(ctx context.Context, f *fakeSystem, args []string) (utilityOutput, error) {
		f.mountAt(args[1], args[0])
		<-ctx.Done()
		return utilityOutput{}, ctx.Err()
	}
	begin := time.Now()
	_, err := openWith(context.Background(), testSource(), opt, f)
	if time.Since(begin) > 5*time.Second {
		t.Errorf("the mount timeout did not bound the mount: %v", time.Since(begin))
	}
	got := failure(t, err, KindTimeout, "did not finish in time and was killed")
	if !errors.Is(err, context.DeadlineExceeded) || !errors.Is(got, context.DeadlineExceeded) {
		t.Errorf("error = %v; want it to wrap the deadline", err)
	}
	nothingLeft(t, f, opt)
}

// TestOpenUnprotectedBase is a base directory others may enter, that is not
// the service user's, or that is a symbolic link: nothing is made.
func TestOpenUnprotectedBase(t *testing.T) {
	for _, test := range []struct {
		name, kind string
		owner      int
		mode       fs.FileMode
	}{
		{"world-readable", "dir", fakeOwner, 0o755},
		{"group-readable", "dir", fakeOwner, 0o740},
		{"of another user", "dir", 0, 0o700},
		{"a symbolic link", "link", fakeOwner, 0o700},
	} {
		t.Run(test.name, func(t *testing.T) {
			opt, f := testOptions(t)
			f.make(opt.Base, test.mode, test.owner, test.kind)
			_, err := openWith(context.Background(), testSource(), opt, f)
			failure(t, err, KindHost, "cannot prepare the base directory")
			expectLog(t, f, "base")
			if f.open != 0 || len(f.runs) != 0 {
				t.Errorf("open = %d, runs = %d; want nothing", f.open, len(f.runs))
			}
		})
	}
}

// TestCredentialCannotBeWritten is a base directory that cannot hold the
// credentials file: the directories of the operation are removed and
// mount.cifs never runs.
func TestCredentialCannotBeWritten(t *testing.T) {
	opt, f := testOptions(t)
	f.writeErr = errors.New("no space left on device")
	_, err := openWith(context.Background(), testSource(), opt, f)
	got := failure(t, err, KindHost, "cannot write the credentials file next to the mount point: no space left on device")
	if len(got.Left) != 0 || len(f.runs) != 0 {
		t.Errorf("left = %q, runs = %d; want nothing left and no call", got.Left, len(f.runs))
	}
	nothingLeft(t, f, opt)
	expectLog(t, f, "base", "mkdir:op-", "mkdir:mnt", "rmdir:mnt", "rmdir:op-")
}

// TestCredentialCannotBeRemoved is a credentials file that stays after the
// mount: the operation fails, says that the file is there, and takes the
// mount down all the same.
func TestCredentialCannotBeRemoved(t *testing.T) {
	opt, f := testOptions(t)
	f.mountOnOK = true
	f.removeErr = errors.New("read-only file system")
	_, err := openWith(context.Background(), testSource(), opt, f)
	got := failure(t, err, KindHost, "the credentials file could not be removed after the mount")
	if len(f.unmounts) != 1 {
		t.Errorf("the mount stays: %q", f.unmounts)
	}
	if len(got.Left) != 2 || !strings.Contains(got.Left[0], credName+": kept, the credentials file cannot be removed") || !strings.Contains(got.Left[1], "it is not empty: "+credName) {
		t.Errorf("left = %q; want the credentials file named", got.Left)
	}
	if held := baseHolds(f, opt); len(held) != 1 || !strings.HasPrefix(held[0], "op-") {
		t.Errorf("the directory of the operation with the credentials file was removed: %v", held)
	}
	if f.open != 0 {
		t.Errorf("%d directories are open", f.open)
	}
}

// open is a session over a mounted fake host: the options, the host, the
// session, the mount point and the directory of the operation.
func open(t *testing.T) (Options, *fakeSystem, *Session, string, string) {
	t.Helper()
	opt, f := testOptions(t)
	f.mountOnOK = true
	session, err := openWith(context.Background(), testSource(), opt, f)
	if err != nil {
		t.Fatal(err)
	}
	point := session.Path()
	return opt, f, session, point, filepath.Dir(point)
}

// TestCloseBusy is a mount a process still uses: nothing is unmounted or
// removed, the error says what stays, and a second Close does nothing more.
func TestCloseBusy(t *testing.T) {
	opt, f, session, point, opPath := open(t)
	f.unmountErr = fmt.Errorf("%w: device or resource busy", errMountBusy)
	err := session.Close()
	got := failure(t, err, KindHost, "stay on the host")
	if len(f.mounts) != 1 || len(baseHolds(f, opt)) != 1 {
		t.Errorf("the busy mount or its directory was removed: mounts %v, base %v", f.mounts, baseHolds(f, opt))
	}
	leftIs(t, got, point+": kept, the mount is busy: a process still uses it", opPath+": kept, it holds the mount point")
	if op := f.nodeAt(opPath); op == nil || op.children[mountPointName] == nil || op.children[credName] != nil {
		t.Errorf("the directory of the operation holds %v; want the mount point and no credentials file", names(op))
	}
	if f.open != 0 {
		t.Errorf("%d directories are open after Close", f.open)
	}
	if err := session.Close(); !errors.Is(err, errMountBusy) {
		t.Errorf("a second Close = %v; want the same failure", err)
	}
	if len(f.unmounts) != 1 {
		t.Errorf("a second Close tried the unmount again: %q", f.unmounts)
	}
}

// TestCloseLeavesWhatIsNotItsOwn is a mount at the mount point that the
// operation did not make, a filesystem mounted inside, or a mount table
// that cannot be read: nothing is unmounted or removed.
func TestCloseLeavesWhatIsNotItsOwn(t *testing.T) {
	for _, test := range []struct {
		name    string
		arrange func(f *fakeSystem, point string)
		reason  string
	}{
		{"another source", func(f *fakeSystem, point string) { f.mounts[point].source = "//192.168.0.234/other" },
			"not the mount the operation made"},
		{"another mount", func(f *fakeSystem, point string) { f.mounts[point].id = "999" },
			"not the mount the operation made"},
		{"a filesystem mounted inside", func(f *fakeSystem, point string) {
			f.mounts[point+"/inside"] = &fakeMount{id: "998", device: "0:99", fstype: "tmpfs", source: "tmpfs", options: "rw", super: "rw"}
		}, "is mounted inside it"},
		{"the mount table cannot be read", func(f *fakeSystem, point string) { f.tableErr = errors.New("boom") },
			"the mount table cannot be read: boom"},
	} {
		t.Run(test.name, func(t *testing.T) {
			opt, f, session, point, opPath := open(t)
			test.arrange(f, point)
			got := failure(t, session.Close(), KindHost, "stay on the host")
			if len(f.unmounts) != 0 {
				t.Errorf("something was unmounted: %q", f.unmounts)
			}
			if len(got.Left) != 2 || !strings.HasPrefix(got.Left[0], point+": kept, ") || !strings.Contains(got.Left[0], test.reason) || got.Left[1] != opPath+": kept, it holds the mount point" {
				t.Errorf("left = %q; want %s kept because %s", got.Left, point, test.reason)
			}
			if len(f.mounts) == 0 || len(baseHolds(f, opt)) != 1 || f.open != 0 {
				t.Errorf("mounts = %v, base = %v, open = %d; want everything kept and every descriptor closed", f.mounts, baseHolds(f, opt), f.open)
			}
		})
	}
}

// TestCloseUnmountFails is an unmount that fails for another reason than
// busy, and one that reports success and leaves the mount: the mount stays
// and is reported.
func TestCloseUnmountFails(t *testing.T) {
	for _, test := range []struct {
		name    string
		arrange func(f *fakeSystem)
		reason  string
	}{
		{"an error", func(f *fakeSystem) { f.unmountErr = errors.New("input/output error") },
			"it cannot be unmounted: input/output error"},
		{"success without an unmount", func(f *fakeSystem) { f.unmountKeeps = true },
			"it is still a mount point of //192.168.0.234/reports after the unmount"},
	} {
		t.Run(test.name, func(t *testing.T) {
			_, f, session, point, opPath := open(t)
			test.arrange(f)
			got := failure(t, session.Close(), KindHost, "stay on the host")
			leftIs(t, got, point+": kept, "+test.reason, opPath+": kept, it holds the mount point")
			if len(f.unmounts) != 1 || len(f.mounts) != 1 {
				t.Errorf("unmounts = %q, mounts = %v", f.unmounts, f.mounts)
			}
		})
	}
}

// TestCloseMountAlreadyGone is a mount that someone else took down before
// Close: nothing is unmounted, and the directories are removed.
func TestCloseMountAlreadyGone(t *testing.T) {
	opt, f, session, point, _ := open(t)
	delete(f.mounts, point)
	f.nodeAt(point).device = fakeDevice
	if err := session.Close(); err != nil {
		t.Fatalf("Close = %v", err)
	}
	if len(f.unmounts) != 0 {
		t.Errorf("something was unmounted: %q", f.unmounts)
	}
	nothingLeft(t, f, opt)
}

// TestCloseLeavesWhatIsNotEmpty is a mount point that is not empty after
// the unmount, and a mount point that is no longer the directory the
// operation made: both stay and are reported.
func TestCloseLeavesWhatIsNotEmpty(t *testing.T) {
	for _, test := range []struct {
		name    string
		arrange func(f *fakeSystem, opPath string)
		reason  string
	}{
		{"not empty", func(f *fakeSystem, opPath string) {
			f.nodeAt(opPath).children[mountPointName].children["left.txt"] = &fakeNode{id: "x", mode: 0o644}
		}, "it is not empty: left.txt"},
		{"replaced", func(f *fakeSystem, opPath string) {
			f.nodeAt(opPath).children[mountPointName] = &fakeNode{dir: true, mode: 0o700, id: "newcomer", device: fakeDevice, children: map[string]*fakeNode{}}
		}, "it is no longer the directory the operation made"},
	} {
		t.Run(test.name, func(t *testing.T) {
			opt, f, session, point, opPath := open(t)
			test.arrange(f, opPath)
			got := failure(t, session.Close(), KindHost, "stay on the host")
			if len(f.unmounts) != 1 || len(f.mounts) != 0 {
				t.Errorf("unmounts = %q, mounts = %v; want the mount of the operation taken down", f.unmounts, f.mounts)
			}
			leftIs(t, got, point+": kept, "+test.reason, opPath+": kept, it is not empty: "+mountPointName)
			if len(baseHolds(f, opt)) != 1 || f.open != 0 {
				t.Errorf("base = %v, open = %d; want the directories kept and every descriptor closed", baseHolds(f, opt), f.open)
			}
		})
	}
}

// TestCloseInspectionFailures is a directory of the operation that cannot
// be opened, inspected or removed during the cleanup: it stays and is
// reported, the mount of the operation is taken down all the same, and the
// error underneath is kept for errors.Is.
func TestCloseInspectionFailures(t *testing.T) {
	boom := errors.New("input/output error")
	for _, test := range []struct {
		name    string
		arrange func(f *fakeSystem)
		want    []string
	}{
		{"the mount point cannot be opened", func(f *fakeSystem) { f.openErrs = map[string]error{mountPointName: boom} },
			[]string{"it cannot be opened: input/output error", "it is not empty: mnt"}},
		{"the mount point cannot be inspected", func(f *fakeSystem) { f.statErrs = map[string]error{mountPointName: boom} },
			[]string{"it cannot be inspected: input/output error", "it is not empty: mnt"}},
		{"the mount point cannot be removed", func(f *fakeSystem) { f.rmdirErrs = map[string]error{mountPointName: boom} },
			[]string{"it cannot be removed: input/output error", "it is not empty: mnt"}},
		{"the directory of the operation cannot be opened", func(f *fakeSystem) { f.openErrs = map[string]error{"<op>": boom} },
			[]string{"it cannot be opened: input/output error"}},
		{"the directory of the operation cannot be inspected", func(f *fakeSystem) { f.statErrs = map[string]error{"<op>": boom} },
			[]string{"it cannot be inspected: input/output error"}},
		{"the directory of the operation cannot be removed", func(f *fakeSystem) { f.rmdirErrs = map[string]error{"<op>": boom} },
			[]string{"it cannot be removed: input/output error"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			_, f, session, point, opPath := open(t)
			test.arrange(f)
			got := failure(t, session.Close(), KindHost, "stay on the host")
			if !errors.Is(got, boom) {
				t.Errorf("the error underneath is lost: %v", got)
			}
			if len(got.Left) != len(test.want) {
				t.Fatalf("left = %q; want %d entries", got.Left, len(test.want))
			}
			for i, want := range test.want {
				path := point
				if strings.HasPrefix(want, "it is not empty") || len(test.want) == 1 {
					path = opPath
				}
				if got.Left[i] != path+": kept, "+want {
					t.Errorf("left[%d] = %q; want %q", i, got.Left[i], path+": kept, "+want)
				}
			}
			if len(f.unmounts) != 1 || len(f.mounts) != 0 || f.open != 0 {
				t.Errorf("unmounts = %q, mounts = %v, open = %d; want the mount taken down and nothing open", f.unmounts, f.mounts, f.open)
			}
		})
	}
}

// TestCloseOperationDirectoryReplaced is a directory of the operation that
// is no longer the one the operation made: it stays.
func TestCloseOperationDirectoryReplaced(t *testing.T) {
	opt, f, session, _, opPath := open(t)
	base := f.nodeAt(opt.Base)
	base.children[filepath.Base(opPath)] = &fakeNode{dir: true, mode: 0o700, owner: fakeOwner, id: "newcomer", device: fakeDevice, children: map[string]*fakeNode{}}
	got := failure(t, session.Close(), KindHost, "stay on the host")
	leftIs(t, got, opPath+": kept, it is no longer the directory the operation made")
	if len(f.unmounts) != 1 || len(f.mounts) != 0 {
		t.Errorf("unmounts = %q, mounts = %v; want the mount taken down", f.unmounts, f.mounts)
	}
}

// TestCloseBudget is a cleanup whose budget is spent before it reaches the
// mount: the mount and the directories stay and are reported, and the error
// is of the timeout.
func TestCloseBudget(t *testing.T) {
	opt, f := testOptions(t)
	f.mountOnOK = true
	opt.CleanupTimeout = 5 * time.Millisecond
	session, err := openWith(context.Background(), testSource(), opt, f)
	if err != nil {
		t.Fatal(err)
	}
	f.tableDelay = 20 * time.Millisecond // the budget is gone once the table was read
	point, opPath := session.Path(), filepath.Dir(session.Path())
	got := failure(t, session.Close(), KindTimeout, "did not finish within its timeout")
	if len(f.unmounts) != 0 || len(f.mounts) != 1 {
		t.Errorf("something was taken down without a budget: %q, %v", f.unmounts, f.mounts)
	}
	leftIs(t, got, point+": kept, the cleanup budget was spent", opPath+": kept, it holds the mount point")
	if !errors.Is(got, context.DeadlineExceeded) {
		t.Errorf("the error does not wrap the deadline: %v", got)
	}
	if f.open != 0 {
		t.Errorf("%d directories are open after Close", f.open)
	}
}

// TestWith is the one-call form: the mount is taken down whether the
// function succeeded or failed, both errors are reported, and nothing runs
// when the session cannot be opened.
func TestWith(t *testing.T) {
	opt, f := testOptions(t)
	f.mountOnOK = true
	called := ""
	err := with(context.Background(), func(ctx context.Context, path string) error {
		called = path
		if _, mounted := f.mounts[path]; !mounted {
			t.Errorf("the share is not mounted at %q during the function", path)
		}
		return nil
	}, func() (*Session, error) { return openWith(context.Background(), testSource(), opt, f) })
	if err != nil || called == "" {
		t.Fatalf("With = %v, called with %q", err, called)
	}
	nothingLeft(t, f, opt)

	for _, test := range []struct {
		name     string
		busy     bool
		wantBoth bool
	}{
		{"the function failed", false, false},
		{"the function failed and the mount is busy", true, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			opt, f := testOptions(t)
			f.mountOnOK = true
			f.unmountErr = nil
			if test.busy {
				f.unmountErr = fmt.Errorf("%w: device or resource busy", errMountBusy)
			}
			operationErr := errors.New("the operation failed")
			err := with(context.Background(), func(context.Context, string) error { return operationErr },
				func() (*Session, error) { return openWith(context.Background(), testSource(), opt, f) })
			if !errors.Is(err, operationErr) {
				t.Errorf("With = %v; want the error of the function", err)
			}
			if errors.Is(err, errMountBusy) != test.wantBoth {
				t.Errorf("With = %v; want the error of the cleanup reported %v", err, test.wantBoth)
			}
			if f.open != 0 || len(f.unmounts) != 1 {
				t.Errorf("open = %d, unmounts = %q; want the mount taken down once and nothing open", f.open, f.unmounts)
			}
		})
	}

	called = ""
	err = with(context.Background(), func(context.Context, string) error { called = "called"; return nil },
		func() (*Session, error) { return nil, errors.New("no session") })
	if err == nil || err.Error() != "no session" || called != "" {
		t.Errorf("With = %v, called %q; want the error of the opening and no call", err, called)
	}
}

// TestOnThisHost refuses the mount where the layer refuses it.
func TestOnThisHost(t *testing.T) {
	if runtime.GOOS == "linux" {
		t.Skip("the Linux layer is exercised with a stub mount.cifs in system_linux_test.go")
	}
	if _, err := Open(context.Background(), testSource()); !errors.Is(err, ErrUnsupported) {
		t.Errorf("Open = %v; want ErrUnsupported", err)
	}
	called := false
	err := With(context.Background(), testSource(), func(context.Context, string) error { called = true; return nil })
	if !errors.Is(err, ErrUnsupported) || called {
		t.Errorf("With = %v, called = %v; want ErrUnsupported and no call", err, called)
	}
	if _, err := OpenOptions(nil, testSource(), DefaultOptions()); err == nil || err.Error() != "smbsource: nil context" {
		t.Errorf("OpenOptions with a nil context = %v", err)
	}
	if err := Validate(testSource()); err != nil {
		t.Errorf("Validate = %v on any system", err)
	}
}
