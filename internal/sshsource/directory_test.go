package sshsource

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
)

// TestCheckDirectoryPath refuses what is not one absolute path, and takes
// the rest as data: spaces, quotes and letters of any alphabet are nothing
// but bytes of a name.
func TestCheckDirectoryPath(t *testing.T) {
	bad := []struct {
		name string
		path string
		want string
	}{
		{"empty", "", "the path is empty"},
		{"relative", "home/backupuser", "not absolute"},
		{"a dot for here", "./home", "not absolute"},
		{"tilde", "~", "~ in place of the home directory"},
		{"tilde under the root", "/~/documents", "~ in place of the home directory"},
		{"a user with a tilde", "/~backupuser/documents", "~ in place of the home directory"},
		{"NUL", "/home/\x00", "contains NUL"},
		{"a newline", "/home/backupuser\n/documents", "control character"},
		{"a carriage return", "/home/backupuser\r", "control character"},
		{"a tab", "/home/backupuser\t", "control character"},
		{"an escape", "/home/\x1b[31m", "control character"},
		{"DEL", "/home/\x7f", "control character"},
		{"a dot component", "/home/./backupuser", ". as a component"},
		{"a dot-dot component", "/home/backupuser/../documents", ".. as a component"},
		{"a dot-dot after the root", "/../home", ".. as a component"},
		{"a doubled slash", "/home//backupuser", "empty component"},
		{"a trailing slash", "/home/backupuser/", "empty component"},
		{"too long", "/" + strings.Repeat("a", MaxPathLen), "longer than 4096 bytes"},
	}
	for _, test := range bad {
		t.Run(test.name, func(t *testing.T) {
			err := checkDirectoryPath(test.path)
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("checkDirectoryPath(%q) = %v; want it to say %q", test.path, err, test.want)
			}
			if !strings.HasPrefix(err.Error(), "sshsource: ") {
				t.Errorf("error = %q; want the prefix of the package", err)
			}
		})
	}
	for _, path := range []string{
		"/",
		"/home",
		"/home/backupuser/documents",
		"/home/backupuser/my data 'quoted' and \"double\"",
		"/home/дамаск/Отчёт за год",
		"/home/backupuser/$(id; rm -rf /)",
		"/home/backupuser/`id`",
		"/home/backupuser/*?[a-z]",
		`/home/backupuser/\\backslash`,
		"/home/backupuser/;|&<>",
		"/home/backupuser/~inside", "/home/backupuser/a..b", "/home/backupuser/.hidden", "/home/backupuser/...",
		"/" + strings.Repeat("a", MaxPathLen-1),
	} {
		if err := checkDirectoryPath(path); err != nil {
			t.Errorf("checkDirectoryPath(%q) = %v; want it accepted", path, err)
		}
	}
}

// TestPackDirectoryPath is the form the directory script reads: the number
// of the lines, then lines of at most pathPieceLen bytes, none of them
// spelling the word sshpass listens for, and none splitting a character.
func TestPackDirectoryPath(t *testing.T) {
	path := "/home/backupuser/Каталог с пробелом и 'кавычкой'/passwords$(id; rm -rf /)"
	packed := packDirectoryPath(path)
	head, rest, found := strings.Cut(packed, "\n")
	if !found {
		t.Fatalf("the input has no first line: %q", packed)
	}
	count, err := strconv.Atoi(head)
	if err != nil {
		t.Fatalf("the first line is not a number: %q", head)
	}
	lines := strings.Split(strings.TrimSuffix(rest, "\n"), "\n")
	if len(lines) != count {
		t.Errorf("%d lines follow a count of %s", len(lines), head)
	}
	if joined := strings.Join(lines, ""); joined != path {
		t.Errorf("the pieces do not make the path back:\n got %q\nwant %q", joined, path)
	}
	for i, line := range lines {
		if len(line) > pathPieceLen {
			t.Errorf("line %d is %d bytes long: %q", i, len(line), line)
		}
		for _, word := range []string{"assw", "passw", "sword"} {
			if strings.Contains(line, word) {
				t.Errorf("line %d can be taken for the prompt: %q", i, line)
			}
		}
		if !utf8Valid(line) {
			t.Errorf("line %d splits a character: %q", i, line)
		}
	}
	if got := packDirectoryPath("/"); got != "1\n/\n" {
		t.Errorf("the root packs to %q", got)
	}
	// A character of two bytes is never split: the lines are at most four
	// bytes and the path comes back whole.
	for _, n := range []int{1, 2, 3, 5, 8} {
		path := "/" + strings.Repeat("ы", n)
		_, rest, _ := strings.Cut(packDirectoryPath(path), "\n")
		if joined := strings.Join(strings.Split(strings.TrimSuffix(rest, "\n"), "\n"), ""); joined != path {
			t.Errorf("%d two-byte characters do not make it back: %q", n, joined)
		}
	}
}

// utf8Valid reports whether text is valid UTF-8, without unicode/utf8 for
// the one call it is needed for.
func utf8Valid(text string) bool {
	for i := 0; i < len(text); {
		if text[i] < 0x80 {
			i++
			continue
		}
		n := 2
		switch {
		case text[i]&0xE0 == 0xC0:
			n = 2
		case text[i]&0xF0 == 0xE0:
			n = 3
		case text[i]&0xF8 == 0xF0:
			n = 4
		default:
			return false
		}
		if i+n > len(text) {
			return false
		}
		for j := 1; j < n; j++ {
			if text[i+j]&0xC0 != 0x80 {
				return false
			}
		}
		i += n
	}
	return true
}

// TestDirectoryCommandCarriesNoPath is what the command that runs on the
// server must never hold: the path, the password, or anything of the
// source. The path is the standard input alone.
func TestDirectoryCommandCarriesNoPath(t *testing.T) {
	path := "/home/backupuser/documents; rm -rf /"
	remote := directoryCommand(path)
	src := testSource()
	args := sshpassArgs("/usr/bin/ssh", connectRequest{
		Host: src.Host, Port: DefaultPort, Login: src.Login, Password: src.Password,
		KnownHosts: "/root/.ssh/known_hosts", Timeout: DefaultConnectTimeout,
		Command: remote.command, Stdin: remote.stdin, NoTTY: remote.noTTY,
	})
	for _, arg := range args {
		if strings.Contains(arg, "documents") || strings.Contains(arg, secret) || strings.Contains(arg, "rm -rf") {
			t.Errorf("an argument carries the path or the password: %q", arg)
		}
	}
	if last := args[len(args)-1]; last != checkDirectoryScript {
		t.Error("the remote command is not the fixed script")
	}
	if args[5] != "-T" {
		t.Errorf("the directory check does not refuse a terminal on the server: %q", args[:6])
	}
	if remote.stdin == "" || strings.Contains(remote.stdin, secret) {
		t.Errorf("the standard input = %q", remote.stdin)
	}
	// The script has no eval, and the path is used quoted or not at all.
	for _, forbidden := range []string{"eval", "$d ", "$(cd", "`"} {
		if strings.Contains(checkDirectoryScript, forbidden) {
			t.Errorf("the script carries %q", forbidden)
		}
	}
	// Without a command the connection runs the fixed true, as before.
	if got := remoteCommandOf(connectRequest{}); got != "true" {
		t.Errorf("an empty command runs %q", got)
	}
}

// TestCheckDirectoryRefusesPathBeforeAnything runs the check with an
// invalid path over the fake layer: nothing runs.
func TestCheckDirectoryRefusesPathBeforeAnything(t *testing.T) {
	f := newFakeSystem()
	opt := testOptions(t)
	record(t, opt.KnownHosts, allRecorded)
	_, err := checkDirectoryWith(context.Background(), testSource(), "/home/backupuser/../x", nil, opt, f)
	if err == nil || !strings.Contains(err.Error(), ".. as a component") {
		t.Fatalf("error = %v", err)
	}
	if len(f.calls) != 0 {
		t.Errorf("a utility ran: %v", f.calls)
	}
}

// TestCheckDirectoryOutcomes is the directory check over the fake layer:
// the early outcomes are those of Check, and the statuses of the script are
// told apart.
func TestCheckDirectoryOutcomes(t *testing.T) {
	recorded := func(f *fakeSystem, _ *Options, kh string) *Consent { record(t, kh, allRecorded); return nil }
	tests := []struct {
		name       string
		prepare    func(f *fakeSystem, opt *Options, kh string) *Consent
		wantStatus Status
		wantEmpty  bool
		wantReason string
		wantErr    string
		wantCalls  string
	}{
		{name: "an unknown key waits for the confirmation, nothing is sent",
			prepare:    func(*fakeSystem, *Options, string) *Consent { return nil },
			wantStatus: UnknownKey, wantCalls: "scan"},
		{name: "a changed key is blocked",
			prepare: func(_ *fakeSystem, _ *Options, kh string) *Consent {
				record(t, kh, "192.168.0.234 "+lineB+"\n")
				return consentFor("192.168.0.234", allKeys...)
			},
			wantStatus: ChangedKey, wantCalls: "scan"},
		{name: "a directory with entries",
			prepare: func(f *fakeSystem, o *Options, kh string) *Consent {
				recorded(f, o, kh)
				f.connectOut = utilityOutput{Status: dirOK, Stdout: []byte("nonempty\n")}
				return nil
			},
			wantStatus: OK, wantCalls: "scan connect"},
		{name: "an empty directory is a success and says so",
			prepare: func(f *fakeSystem, o *Options, kh string) *Consent {
				recorded(f, o, kh)
				f.connectOut = utilityOutput{Status: dirEmpty, Stdout: []byte("empty\n")}
				return nil
			},
			wantStatus: OK, wantEmpty: true, wantCalls: "scan connect"},
		{name: "rsync is missing",
			prepare: func(f *fakeSystem, o *Options, kh string) *Consent {
				recorded(f, o, kh)
				f.connectOut = utilityOutput{Status: dirNoRsync, Stderr: "rsync-missing\r\n"}
				return nil
			},
			wantStatus: Failed, wantReason: "rsync is not in the PATH of the login", wantCalls: "scan connect"},
		{name: "the directory does not exist",
			prepare: func(f *fakeSystem, o *Options, kh string) *Consent {
				recorded(f, o, kh)
				f.connectOut = utilityOutput{Status: dirNotFound, Stderr: "not-found\r\n"}
				return nil
			},
			wantStatus: Failed, wantReason: "the directory does not exist", wantCalls: "scan connect"},
		{name: "the path is a file",
			prepare: func(f *fakeSystem, o *Options, kh string) *Consent {
				recorded(f, o, kh)
				f.connectOut = utilityOutput{Status: dirNotDirectory, Stderr: "not-a-directory\r\n"}
				return nil
			},
			wantStatus: Failed, wantReason: "the path is not a directory", wantCalls: "scan connect"},
		{name: "the directory cannot be entered",
			prepare: func(f *fakeSystem, o *Options, kh string) *Consent {
				recorded(f, o, kh)
				f.connectOut = utilityOutput{Status: dirCannotEnter, Stderr: "cannot-enter\r\n"}
				return nil
			},
			wantStatus: Failed, wantReason: "cannot enter the directory", wantCalls: "scan connect"},
		{name: "the directory cannot be read",
			prepare: func(f *fakeSystem, o *Options, kh string) *Consent {
				recorded(f, o, kh)
				f.connectOut = utilityOutput{Status: dirCannotRead, Stderr: "cannot-read\r\n"}
				return nil
			},
			wantStatus: Failed, wantReason: "cannot read the entries", wantCalls: "scan connect"},
		{name: "the wrong password is told from the directory",
			prepare: func(f *fakeSystem, o *Options, kh string) *Consent {
				recorded(f, o, kh)
				f.connectOut = utilityOutput{Status: sshpassWrongPassword}
				return nil
			},
			wantStatus: Failed, wantReason: "authorization failed: the server rejected the password", wantCalls: "scan connect"},
		{name: "the connection failed",
			prepare: func(f *fakeSystem, o *Options, kh string) *Consent {
				recorded(f, o, kh)
				f.connectOut = utilityOutput{Status: sshFailure, Stderr: "ssh: connect to host 192.168.0.234 port 22: Connection refused"}
				return nil
			},
			wantStatus: Failed, wantReason: "connection failed", wantCalls: "scan connect"},
		{name: "the host key changed during the connection",
			prepare: func(f *fakeSystem, o *Options, kh string) *Consent {
				recorded(f, o, kh)
				f.connectOut = utilityOutput{Status: sshFailure, Stderr: "Host key verification failed."}
				return nil
			},
			wantStatus: ChangedKey, wantReason: "host key verification failed", wantCalls: "scan connect"},
		{name: "the input of the script was not delivered",
			prepare: func(f *fakeSystem, o *Options, kh string) *Consent {
				recorded(f, o, kh)
				f.connectOut = utilityOutput{Status: dirNoInput}
				return nil
			},
			wantStatus: Failed, wantReason: "could not deliver the path", wantCalls: "scan connect"},
		{name: "not Linux",
			prepare: func(f *fakeSystem, _ *Options, _ string) *Consent { f.unsup = true; return nil },
			wantErr: "available on Linux only", wantCalls: ""},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			f := newFakeSystem()
			opt := testOptions(t)
			consent := test.prepare(f, &opt, opt.KnownHosts)
			result, err := checkDirectoryWith(context.Background(), testSource(), "/home/backupuser/documents", consent, opt, f)
			if test.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), test.wantErr) {
					t.Fatalf("error = %v; want it to say %q", err, test.wantErr)
				}
			} else if err != nil {
				t.Fatalf("error = %v", err)
			}
			if result.Status != test.wantStatus || result.OK != (test.wantStatus == OK) || result.Empty != test.wantEmpty {
				t.Errorf("status = %q, OK = %v, Empty = %v; want %q, %v, %v", result.Status, result.OK, result.Empty, test.wantStatus, test.wantStatus == OK, test.wantEmpty)
			}
			if !strings.Contains(result.Reason, test.wantReason) {
				t.Errorf("reason = %q; want it to say %q", result.Reason, test.wantReason)
			}
			if got := strings.Join(f.calls, " "); got != test.wantCalls {
				t.Errorf("calls = %q; want %q", got, test.wantCalls)
			}
			text := result.Reason + result.RemoveCommand + fmtError(err)
			if strings.Contains(text, secret) {
				t.Errorf("the password is in the result or the error")
			}
		})
	}
}

func fmtError(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// TestCheckDirectoryOnThisHost refuses the check where the layer refuses it.
func TestCheckDirectoryOnThisHost(t *testing.T) {
	if runtime.GOOS == "linux" {
		t.Skip("the Linux layer is exercised with stub utilities in system_linux_test.go")
	}
	if _, err := CheckDirectory(context.Background(), testSource(), "/home/backupuser/documents", nil); !errors.Is(err, ErrUnsupported) {
		t.Errorf("CheckDirectory = %v; want ErrUnsupported", err)
	}
	if _, err := CheckDirectory(context.Background(), testSource(), "relative", nil); !errors.Is(err, ErrUnsupported) && err == nil {
		t.Errorf("CheckDirectory with a relative path = %v", err)
	}
	if _, err := CheckDirectory(nil, testSource(), "/", nil); err == nil || err.Error() != "sshsource: nil context" {
		t.Errorf("CheckDirectory with a nil context = %v", err)
	}
}

// TestCheckDirectoryContext is the deadline of the whole check: the context
// ends it wherever it is, and the error says so.
func TestCheckDirectoryContext(t *testing.T) {
	f := newFakeSystem()
	opt := testOptions(t)
	record(t, opt.KnownHosts, allRecorded)
	f.connectErr = context.DeadlineExceeded
	_, err := checkDirectoryWith(context.Background(), testSource(), "/", nil, opt, f)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("connection ended with the context: error = %v", err)
	}
	if len(f.calls) != 2 || f.request.Command != checkDirectoryScript || f.request.Stdin != "1\n/\n" || !f.request.NoTTY {
		t.Errorf("calls = %q, request = %+v", f.calls, f.request)
	}
}

// The remote script runs in the Linux environment of the source.
func shPath(t *testing.T) string {
	t.Helper()
	if runtime.GOOS != "linux" {
		t.Skip("remote Linux shell test")
	}
	return "/bin/sh"
}

// TestDirectoryScriptRuns is the directory script itself, run by a real sh
// over real directories with a stub rsync first in the PATH: the path goes
// in through the standard input exactly as packDirectoryPath writes it, and
// the status is the one the Go side reads. The directories are made here,
// and nothing in them is changed by the script.
func TestDirectoryScriptRuns(t *testing.T) {
	sh := shPath(t)
	root := t.TempDir()
	bin := filepath.Join(root, "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, "rsync"), []byte("#!/bin/sh\nexit 0\n"), 0755); err != nil {
		t.Fatal(err)
	}
	full := filepath.Join(root, "Каталог с пробелом и 'кавычкой'")
	if err := os.MkdirAll(full, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(full, "a b'c.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(full, ".hidden"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	hiddenOnly := filepath.Join(root, "only-hidden")
	if err := os.MkdirAll(hiddenOnly, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(hiddenOnly, ".secret"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	empty := filepath.Join(root, "empty")
	if err := os.MkdirAll(empty, 0o755); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(root, "a-file")
	if err := os.WriteFile(file, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	for _, test := range []struct {
		name     string
		path     string
		noRsync  bool
		wantCode int
		wantErr  string
	}{
		{"a directory with entries", full, false, dirOK, "nonempty"},
		{"a directory with a hidden entry alone", hiddenOnly, false, dirOK, "nonempty"},
		{"an empty directory", empty, false, dirEmpty, "empty"},
		{"the root", root, false, dirOK, "nonempty"},
		{"a file", file, false, dirNotDirectory, "not-a-directory"},
		{"nothing of that name", filepath.Join(root, "nope"), false, dirNotFound, "not-found"},
		{"rsync is missing", full, true, dirNoRsync, "rsync-missing"},
	} {
		t.Run(test.name, func(t *testing.T) {
			remote := directoryCommand(test.path)
			pathVar := "PATH=" + bin + ":/usr/bin:/bin"
			if test.noRsync {
				pathVar = "PATH=" + filepath.Join(root, "no-bin")
			}
			cmd := exec.Command(sh, "-c", remote.command)
			cmd.Env = []string{pathVar, "LC_ALL=C"}
			cmd.Stdin = strings.NewReader(remote.stdin)
			var out, errOut strings.Builder
			cmd.Stdout, cmd.Stderr = &out, &errOut
			err := cmd.Run()
			code := 0
			if err != nil {
				var exit *exec.ExitError
				if !errors.As(err, &exit) {
					t.Fatal(err)
				}
				code = exit.ExitCode()
			}
			if code != test.wantCode {
				t.Errorf("status = %d; want %d (stdout %q, stderr %q)", code, test.wantCode, out.String(), errOut.String())
			}
			if !strings.Contains(out.String()+errOut.String(), test.wantErr) {
				t.Errorf("output = %q, %q; want it to say %q", out.String(), errOut.String(), test.wantErr)
			}
		})
	}
	// The script wrote nothing on the server: the entries are as they were.
	if entries, _ := os.ReadDir(full); len(entries) != 2 {
		t.Errorf("the directory has %d entries after the check; want 2", len(entries))
	}
}

// TestDirectoryScriptRefusesBadInput is the script given what
// CheckDirectory would never write: it ends with its own status and runs
// nothing of the path.
func TestDirectoryScriptRefusesBadInput(t *testing.T) {
	sh := shPath(t)
	for _, test := range []struct {
		name  string
		stdin string
		want  int
	}{
		{"nothing", "", dirNoInput},
		{"a count that is not a number", "x\n/home\n", dirNoInput},
		{"fewer lines than the count", "3\n/ho\n/me\n", dirNoInput},
	} {
		t.Run(test.name, func(t *testing.T) {
			cmd := exec.Command(sh, "-c", checkDirectoryScript)
			cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "LC_ALL=C"}
			cmd.Stdin = strings.NewReader(test.stdin)
			err := cmd.Run()
			code := 0
			if err != nil {
				var exit *exec.ExitError
				if !errors.As(err, &exit) {
					t.Fatal(err)
				}
				code = exit.ExitCode()
			}
			if code != test.want {
				t.Errorf("status = %d; want %d", code, test.want)
			}
		})
	}
}

func TestDirectoryNeedsExplicitResult(t *testing.T) {
	for _, status := range []int{dirOK, dirEmpty, dirNoFind} {
		got := describeDirectory(Result{}, utilityOutput{Status: status}, "user", "secret", "")
		if got.OK || got.Status != Failed || got.Reason == "" {
			t.Fatalf("status %d: %+v", status, got)
		}
	}
}
func TestDirectoryShortPath(t *testing.T) {
	if got := packDirectoryPath("/abc"); got != "1\n/abc\n" {
		t.Fatalf("path packet: %q", got)
	}
}
