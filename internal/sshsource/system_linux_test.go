//go:build linux

package sshsource

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

// The real Linux layer, run over stub utilities: this test binary started
// again, once as ssh-keyscan and once as sshpass. Nothing goes to the
// network. A stub reads what it is to do from a file in its $HOME, and it
// writes down what it was given next to it: its arguments, its environment
// and the password descriptor.

const stubModeFile = "sshsource-stub-mode"

// stubSeen is what a stub writes down.
type stubSeen struct {
	Args []string `json:"args"`
	Env  []string `json:"env"`
	FD3  string   `json:"fd3"` // the inherited descriptor sshpass reads the password from
	// In is what the sshpass stub read from the standard input of the
	// process: the packed path of the directory check, nothing for Check.
	In string `json:"in"`
}

// TestMain tells the stub from the test: sshpass is started with -d, ssh-keyscan with -T.
func TestMain(m *testing.M) {
	if len(os.Args) > 1 && (os.Args[1] == "-d" || os.Args[1] == "-T") {
		os.Exit(stub())
	}
	os.Exit(m.Run())
}

func stub() int {
	home := os.Getenv("HOME")
	mode, _ := os.ReadFile(filepath.Join(home, stubModeFile))
	role := "keyscan"
	if os.Args[1] == "-d" {
		role = "sshpass"
	}
	seen := stubSeen{Args: os.Args[1:], Env: os.Environ()}
	// The standard input is read in the role of sshpass only: it is what
	// the remote command would read, the rest of the process needs none.
	if role == "sshpass" {
		data, _ := io.ReadAll(os.Stdin)
		seen.In = string(data)
	}
	// The descriptor is looked at in both roles: sshpass must inherit it,
	// ssh-keyscan must not carry the password.
	var status syscall.Stat_t
	if syscall.Fstat(passwordFD, &status) != nil {
		seen.FD3 = "<closed>"
	} else if file := os.NewFile(uintptr(passwordFD), "password"); file != nil {
		data, _ := io.ReadAll(file)
		seen.FD3 = string(data)
		file.Close()
	}
	encoded, _ := json.Marshal(seen)
	os.WriteFile(filepath.Join(home, "sshsource-stub-seen-"+role+".json"), append(encoded, '\n'), 0o600)

	switch string(mode) {
	case "hang":
		time.Sleep(time.Minute)
	}
	if role == "keyscan" {
		switch string(mode) {
		case "none":
			return 1
		case "garbage":
			fmt.Fprintln(os.Stdout, "garbage")
		default:
			fmt.Fprint(os.Stdout, scanOutput)
		}
		return 0
	}
	switch string(mode) {
	case "wrong":
		fmt.Fprintln(os.Stderr, "SSHPASS: detected prompt, again. Wrong password. Terminating.")
		return sshpassWrongPassword
	case "refused":
		fmt.Fprintln(os.Stderr, "ssh: connect to host 192.168.0.234 port 22: Connection refused")
		return sshFailure
	case "denied":
		fmt.Fprintln(os.Stderr, "Permission denied (password).")
		return sshFailure
	// The directory modes play the server: the remote command, the last
	// argument, is run by /bin/sh over the standard input the process was
	// given, as the sshd of the server would run it, without a terminal.
	case "dir":
		return runRemote(os.Args[len(os.Args)-1], seen.In, "")
	case "dir-norsync":
		return runRemote(os.Args[len(os.Args)-1], seen.In, "PATH="+home+"/empty-path")
	}
	return 0
}

// runRemote is the server's side of the directory check: the fixed script
// under /bin/sh with the standard input the connection carried and, when
// env is not empty, that alone in place of the environment.
func runRemote(command, input, env string) int {
	cmd := exec.Command("/bin/sh", "-c", command)
	if env != "" {
		cmd.Env = []string{env, "LC_ALL=C"}
	}
	cmd.Stdin = strings.NewReader(input)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	err := cmd.Run()
	if err == nil {
		return 0
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return exit.ExitCode()
	}
	fmt.Fprintln(os.Stderr, "stub: cannot run /bin/sh:", err)
	return sshFailure
}

const stubPassword = "stub-password"

// stubOptions are the options over the stubs, with a home directory of
// their own: the stubs are this binary, the mode tells them what to do.
func stubOptions(t *testing.T, mode string) (Options, string) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	if err := os.WriteFile(filepath.Join(home, stubModeFile), []byte(mode), 0o600); err != nil {
		t.Fatal(err)
	}
	return Options{SSH: os.Args[0], KeyScan: os.Args[0], SshPass: os.Args[0]}, home
}

func stubSeenBy(t *testing.T, home, role string) stubSeen {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(home, "sshsource-stub-seen-"+role+".json"))
	if err != nil {
		t.Fatalf("the %s stub wrote nothing down: %v", role, err)
	}
	var seen stubSeen
	if err := json.Unmarshal(data, &seen); err != nil {
		t.Fatal(err)
	}
	return seen
}

func TestLinuxStubCheck(t *testing.T) {
	opt, home := stubOptions(t, "ok")
	sys, err := hostSystem(opt)
	if err != nil {
		t.Fatal(err)
	}
	src := Source{Host: "192.168.0.234", Login: "backupuser", Password: stubPassword}
	first, err := checkWith(context.Background(), src, nil, opt, sys)
	if err != nil || first.Status != UnknownKey {
		t.Fatalf("first check = %q, %v; want %q", first.Status, err, UnknownKey)
	}
	if _, err := os.Stat(filepath.Join(home, ".ssh", "known_hosts")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the first check wrote known_hosts: %v", err)
	}
	if seen := stubSeenBy(t, home, "keyscan"); !slices.Equal(seen.Args, []string{"-T", "10", "-p", "22", "192.168.0.234"}) {
		t.Errorf("ssh-keyscan arguments = %q", seen.Args)
	}
	if _, err := os.Stat(filepath.Join(home, "sshsource-stub-seen-sshpass.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the password was sent before the confirmation")
	}

	second, err := checkWith(context.Background(), src, consentFor(first.Address, first.Keys...), opt, sys)
	if err != nil || second.Status != OK {
		t.Fatalf("second check = %q, %v; want %q (%s)", second.Status, err, OK, second.Reason)
	}
	if got, _ := os.ReadFile(filepath.Join(home, ".ssh", "known_hosts")); string(got) != allConsented {
		t.Errorf("known_hosts = %q", got)
	}

	seen := stubSeenBy(t, home, "sshpass")
	self, err := exec.LookPath(os.Args[0])
	if err != nil {
		t.Fatal(err)
	}
	wantArgs := []string{"-d", "3", self, "-F", "/dev/null",
		"-o", "UserKnownHostsFile=" + filepath.Join(home, ".ssh", "known_hosts"),
		"-o", "GlobalKnownHostsFile=/dev/null",
		"-o", "StrictHostKeyChecking=yes",
		"-o", "UpdateHostKeys=no",
		"-o", "VerifyHostKeyDNS=no",
		"-o", "IdentityAgent=none",
		"-o", "IdentityFile=none",
		"-o", "PubkeyAuthentication=no",
		"-o", "PreferredAuthentications=password,keyboard-interactive",
		"-o", "ControlPath=none",
		"-o", "LogLevel=ERROR",
		"-o", "ConnectTimeout=10",
		"-l", "backupuser", "-p", "22", "192.168.0.234", "true"}
	if !slices.Equal(seen.Args, wantArgs) {
		t.Errorf("sshpass arguments:\n got %q\nwant %q", seen.Args, wantArgs)
	}
	// The password is in the inherited descriptor, and nowhere else.
	if seen.FD3 != stubPassword+"\n" {
		t.Errorf("descriptor %d = %q", passwordFD, seen.FD3)
	}
	for _, text := range append(seen.Args, seen.Env...) {
		if strings.Contains(text, stubPassword) {
			t.Errorf("the password is in an argument or the environment: %q", text)
		}
	}
	if len(seen.Env) != 3 {
		t.Errorf("environment = %q; want PATH, HOME and LC_ALL alone", seen.Env)
	}
	for _, want := range []string{"HOME=" + home, "LC_ALL=C"} {
		if !contains(seen.Env, want) {
			t.Errorf("environment %q lacks %q", seen.Env, want)
		}
	}
	for _, name := range []string{"SSH_AUTH_SOCK", "SSH_AGENT_PID", "SSH_ASKPASS", "SSH_PASS", "SSHPASS", "DISPLAY"} {
		if envHas(seen.Env, name) {
			t.Errorf("environment carries %s", name)
		}
	}
	if seen := stubSeenBy(t, home, "keyscan"); strings.Contains(seen.FD3, stubPassword) {
		t.Errorf("ssh-keyscan inherited the password: %q", seen.FD3)
	}
}

func TestLinuxStubOutcomes(t *testing.T) {
	for _, test := range []struct {
		mode       string
		wantStatus Status
		wantReason string
	}{
		{"ok", OK, ""},
		{"wrong", Failed, "authorization failed: the server rejected the password of backupuser"},
		{"denied", Failed, "authorization failed: the server did not accept the password of backupuser"},
		{"refused", Failed, "connection failed: ssh: connect to host 192.168.0.234 port 22: Connection refused"},
	} {
		t.Run(test.mode, func(t *testing.T) {
			opt, home := stubOptions(t, test.mode)
			if err := os.MkdirAll(filepath.Join(home, ".ssh"), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(home, ".ssh", "known_hosts"), []byte(allRecorded), 0o600); err != nil {
				t.Fatal(err)
			}
			sys, err := hostSystem(opt)
			if err != nil {
				t.Fatal(err)
			}
			result, err := checkWith(context.Background(), Source{Host: "192.168.0.234", Login: "backupuser", Password: stubPassword}, nil, opt, sys)
			if err != nil {
				t.Fatal(err)
			}
			if result.Status != test.wantStatus || !strings.HasPrefix(result.Reason, test.wantReason) {
				t.Errorf("check = %q, %q; want %q, %q", result.Status, result.Reason, test.wantStatus, test.wantReason)
			}
			if strings.Contains(result.Reason, stubPassword) {
				t.Errorf("the reason carries the password: %q", result.Reason)
			}
		})
	}
	for _, test := range []struct {
		mode   string
		status Status
		reason string
		err    string
	}{
		{mode: "none", status: Failed, reason: "ssh-keyscan returned none (exit status 1)"},
		{mode: "garbage", err: "returned a line without a host, a type and a key"},
	} {
		t.Run(test.mode, func(t *testing.T) {
			opt, _ := stubOptions(t, test.mode)
			sys, err := hostSystem(opt)
			if err != nil {
				t.Fatal(err)
			}
			result, err := checkWith(context.Background(), Source{Host: "192.168.0.234", Login: "backupuser", Password: stubPassword}, nil, opt, sys)
			if test.err != "" {
				if err == nil || !strings.Contains(err.Error(), test.err) {
					t.Fatalf("error = %v; want it to say %q", err, test.err)
				}
			} else if err != nil || result.Status != test.status || !strings.Contains(result.Reason, test.reason) {
				t.Fatalf("check = %q, %q, %v; want %q, %q", result.Status, result.Reason, err, test.status, test.reason)
			}
		})
	}
}

func TestLinuxStubTimeout(t *testing.T) {
	opt, home := stubOptions(t, "hang")
	if err := os.MkdirAll(filepath.Join(home, ".ssh"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".ssh", "known_hosts"), []byte(allRecorded), 0o600); err != nil {
		t.Fatal(err)
	}
	sys, err := hostSystem(opt)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	started := time.Now()
	_, err = checkWith(ctx, Source{Host: "192.168.0.234", Login: "backupuser", Password: stubPassword}, nil, opt, sys)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("error = %v; want the deadline of the context", err)
	}
	if took := time.Since(started); took > 10*time.Second {
		t.Errorf("the check took %s after the deadline", took)
	}
}

func TestLinuxStubMissingTool(t *testing.T) {
	opt, _ := stubOptions(t, "ok")
	opt.SshPass = "sshpass-that-does-not-exist"
	if _, err := hostSystem(opt); err == nil || !strings.Contains(err.Error(), "sshpass not found in PATH") {
		t.Errorf("hostSystem error = %v; want it to say sshpass is missing", err)
	}
}

// TestLinuxStubDirectory is CheckDirectory over the real Linux layer: the
// sshpass stub reads the packed path from the standard input of the process,
// the password from its own descriptor, and runs the fixed script under
// /bin/sh as the server would run it. The directories are real, under
// $HOME of the stub.
func TestLinuxStubDirectory(t *testing.T) {
	tests := []struct {
		name       string
		mode       string
		make       func(t *testing.T, home string) string // the path to check
		wantStatus Status
		wantEmpty  bool
		wantReason string
	}{
		{name: "a directory with entries", mode: "dir", wantStatus: OK,
			make: func(t *testing.T, home string) string {
				path := filepath.Join(home, "Каталог с пробелом и 'кавычкой'")
				mkdir(t, path)
				write(t, filepath.Join(path, "a b.txt"))
				write(t, filepath.Join(path, ".secret"))
				return path
			}},
		{name: "a hidden entry alone is an entry", mode: "dir", wantStatus: OK,
			make: func(t *testing.T, home string) string {
				path := filepath.Join(home, "only-hidden")
				mkdir(t, path)
				write(t, filepath.Join(path, ".secret"))
				return path
			}},
		{name: "an empty directory", mode: "dir", wantStatus: OK, wantEmpty: true,
			make: func(t *testing.T, home string) string {
				path := filepath.Join(home, "пустой")
				mkdir(t, path)
				return path
			}},
		{name: "a file is not a directory", mode: "dir", wantStatus: Failed, wantReason: "the path is not a directory",
			make: func(t *testing.T, home string) string {
				path := filepath.Join(home, "a-file")
				write(t, path)
				return path
			}},
		{name: "nothing of that name", mode: "dir", wantStatus: Failed, wantReason: "the directory does not exist",
			make: func(_ *testing.T, home string) string { return filepath.Join(home, "no-such-directory") }},
		{name: "a directory that cannot be entered", mode: "dir", wantStatus: Failed, wantReason: "cannot enter the directory",
			make: func(t *testing.T, home string) string {
				if os.Getuid() == 0 { // root enters anything
					t.Skip("root is not refused a directory")
				}
				path := filepath.Join(home, "closed")
				mkdir(t, path)
				if err := os.Chmod(path, 0o000); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { os.Chmod(path, 0o700) })
				return path
			}},
		{name: "a directory that cannot be read", mode: "dir", wantStatus: Failed, wantReason: "cannot read the entries",
			make: func(t *testing.T, home string) string {
				if os.Getuid() == 0 { // root reads anything
					t.Skip("root is not refused a listing")
				}
				path := filepath.Join(home, "unreadable")
				mkdir(t, path)
				write(t, filepath.Join(path, "hidden-from-the-listing"))
				if err := os.Chmod(path, 0o111); err != nil { // may be entered, not read
					t.Fatal(err)
				}
				t.Cleanup(func() { os.Chmod(path, 0o700) })
				return path
			}},
		{name: "rsync is missing", mode: "dir-norsync", wantStatus: Failed, wantReason: "rsync is not in the PATH",
			make: func(t *testing.T, home string) string {
				path := filepath.Join(home, "directory-without-rsync-tool")
				mkdir(t, path)
				return path
			}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			opt, home := stubOptions(t, test.mode)
			if err := os.MkdirAll(filepath.Join(home, ".ssh"), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(home, ".ssh", "known_hosts"), []byte(allRecorded), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(filepath.Join(home, "empty-path"), 0o700); err != nil {
				t.Fatal(err)
			}
			path := test.make(t, home)
			sys, err := hostSystem(opt)
			if err != nil {
				t.Fatal(err)
			}
			result, err := checkDirectoryWith(context.Background(), Source{Host: "192.168.0.234", Login: "backupuser", Password: stubPassword}, path, nil, opt, sys)
			if err != nil {
				t.Fatal(err)
			}
			if result.Status != test.wantStatus || result.OK != (test.wantStatus == OK) || result.Empty != test.wantEmpty {
				t.Errorf("check = %q, OK = %v, Empty = %v, %q; want %q, Empty = %v", result.Status, result.OK, result.Empty, result.Reason, test.wantStatus, test.wantEmpty)
			}
			if !strings.Contains(result.Reason, test.wantReason) {
				t.Errorf("reason = %q; want it to say %q", result.Reason, test.wantReason)
			}
			if strings.Contains(result.Reason, stubPassword) {
				t.Errorf("the reason carries the password: %q", result.Reason)
			}

			seen := stubSeenBy(t, home, "sshpass")
			// The path is the standard input alone, packed as the script
			// reads it; the password is in the descriptor alone.
			if seen.In != packDirectoryPath(path) {
				t.Errorf("standard input:\n got %q\nwant %q", seen.In, packDirectoryPath(path))
			}
			if seen.FD3 != stubPassword+"\n" {
				t.Errorf("descriptor %d = %q", passwordFD, seen.FD3)
			}
			if strings.Contains(seen.In, stubPassword) {
				t.Errorf("the standard input carries the password: %q", seen.In)
			}
			for _, line := range strings.Split(strings.TrimSuffix(seen.In, "\n"), "\n")[1:] {
				if len(line) > pathPieceLen {
					t.Errorf("a line of the input is longer than %d bytes: %q", pathPieceLen, line)
				}
			}
			self, err := exec.LookPath(os.Args[0])
			if err != nil {
				t.Fatal(err)
			}
			wantArgs := []string{"-d", "3", self, "-F", "/dev/null", "-T",
				"-o", "UserKnownHostsFile=" + filepath.Join(home, ".ssh", "known_hosts"),
				"-o", "GlobalKnownHostsFile=/dev/null",
				"-o", "StrictHostKeyChecking=yes",
				"-o", "UpdateHostKeys=no",
				"-o", "VerifyHostKeyDNS=no",
				"-o", "IdentityAgent=none",
				"-o", "IdentityFile=none",
				"-o", "PubkeyAuthentication=no",
				"-o", "PreferredAuthentications=password,keyboard-interactive",
				"-o", "ControlPath=none",
				"-o", "LogLevel=ERROR",
				"-o", "ConnectTimeout=10",
				"-l", "backupuser", "-p", "22", "192.168.0.234", checkDirectoryScript}
			if !slices.Equal(seen.Args, wantArgs) {
				t.Errorf("sshpass arguments:\n got %q\nwant %q", seen.Args, wantArgs)
			}
			for _, text := range append(seen.Args, seen.Env...) {
				if strings.Contains(text, stubPassword) || strings.Contains(text, filepath.Base(path)) {
					t.Errorf("an argument or the environment carries the password or the path: %q", text)
				}
			}
			// Check itself is unchanged: it asks for no -T and runs true.
			if seen := stubSeenBy(t, home, "keyscan"); strings.Contains(seen.FD3, stubPassword) {
				t.Errorf("ssh-keyscan inherited the password: %q", seen.FD3)
			}
		})
	}
}

// TestLinuxStubPreview is PreviewDirectory over the real Linux layer: the
// sshpass stub reads the packed path from the standard input of the process,
// the password from its own descriptor, and runs the fixed preview script
// under /bin/sh as the server would run it, over real directories under
// $HOME of the stub. The entries come back as the preview shows them.
func TestLinuxStubPreview(t *testing.T) {
	tests := []struct {
		name       string
		make       func(t *testing.T, home string) string // the path to preview
		wantStatus Status
		wantEmpty  bool
		wantCount  int // entries when OK
		wantReason string
	}{
		{name: "more than ten entries end at ten", wantStatus: OK, wantCount: MaxPreviewEntries,
			make: func(t *testing.T, home string) string {
				path := filepath.Join(home, "Каталог с пробелом")
				mkdir(t, path)
				write(t, filepath.Join(path, "a b.txt"))
				write(t, filepath.Join(path, ".secret"))
				write(t, filepath.Join(path, "line1\nline2"))
				if err := os.Symlink("a b.txt", filepath.Join(path, "link")); err != nil {
					t.Fatal(err)
				}
				for i := 0; i < 12; i++ {
					write(t, filepath.Join(path, fmt.Sprintf("%02d", i)))
				}
				return path
			}},
		{name: "a hidden entry alone is listed", wantStatus: OK, wantCount: 1,
			make: func(t *testing.T, home string) string {
				path := filepath.Join(home, "only-hidden")
				mkdir(t, path)
				write(t, filepath.Join(path, ".secret"))
				return path
			}},
		{name: "an empty directory", wantStatus: OK, wantEmpty: true, wantCount: 0,
			make: func(t *testing.T, home string) string {
				path := filepath.Join(home, "пустой")
				mkdir(t, path)
				return path
			}},
		{name: "a file is not a directory", wantStatus: Failed, wantReason: "the path is not a directory",
			make: func(t *testing.T, home string) string {
				path := filepath.Join(home, "a-file")
				write(t, path)
				return path
			}},
		{name: "nothing of that name", wantStatus: Failed, wantReason: "the directory does not exist",
			make: func(_ *testing.T, home string) string { return filepath.Join(home, "no-such-directory") }},
		{name: "a directory that cannot be entered", wantStatus: Failed, wantReason: "cannot enter the directory",
			make: func(t *testing.T, home string) string {
				if os.Getuid() == 0 { // root enters anything
					t.Skip("root is not refused a directory")
				}
				path := filepath.Join(home, "closed")
				mkdir(t, path)
				if err := os.Chmod(path, 0o000); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { os.Chmod(path, 0o700) })
				return path
			}},
		{name: "a directory that cannot be read is not an empty one", wantStatus: Failed, wantReason: "cannot read the entries",
			make: func(t *testing.T, home string) string {
				if os.Getuid() == 0 { // root reads anything
					t.Skip("root is not refused a listing")
				}
				path := filepath.Join(home, "unreadable")
				mkdir(t, path)
				write(t, filepath.Join(path, "hidden-from-the-listing"))
				if err := os.Chmod(path, 0o111); err != nil { // may be entered, not read
					t.Fatal(err)
				}
				t.Cleanup(func() { os.Chmod(path, 0o700) })
				return path
			}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			opt, home := stubOptions(t, "dir")
			if err := os.MkdirAll(filepath.Join(home, ".ssh"), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(home, ".ssh", "known_hosts"), []byte(allRecorded), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(filepath.Join(home, "empty-path"), 0o700); err != nil {
				t.Fatal(err)
			}
			path := test.make(t, home)
			sys, err := hostSystem(opt)
			if err != nil {
				t.Fatal(err)
			}
			preview, err := checkPreviewWith(context.Background(), Source{Host: "192.168.0.234", Login: "backupuser", Password: stubPassword}, path, nil, opt, sys)
			if err != nil {
				t.Fatal(err)
			}
			result := preview.Result
			if result.Status != test.wantStatus || result.OK != (test.wantStatus == OK) || result.Empty != test.wantEmpty {
				t.Errorf("preview = %q, OK = %v, Empty = %v, %q; want %q, Empty = %v", result.Status, result.OK, result.Empty, result.Reason, test.wantStatus, test.wantEmpty)
			}
			if len(preview.Entries) != test.wantCount {
				t.Errorf("%d entries: %q; want %d", len(preview.Entries), preview.Entries, test.wantCount)
			}
			if result.OK && !slices.Equal(preview.Entries, firstEntries(t, path)) {
				t.Errorf("entries:\n got %q\nwant the first entries of the directory: %q", preview.Entries, firstEntries(t, path))
			}
			if !strings.Contains(result.Reason, test.wantReason) {
				t.Errorf("reason = %q; want it to say %q", result.Reason, test.wantReason)
			}
			if strings.Contains(result.Reason, stubPassword) {
				t.Errorf("the reason carries the password: %q", result.Reason)
			}

			seen := stubSeenBy(t, home, "sshpass")
			// The path is the standard input alone, packed as the script
			// reads it; the password is in the descriptor alone.
			if seen.In != packDirectoryPath(path) {
				t.Errorf("standard input:\n got %q\nwant %q", seen.In, packDirectoryPath(path))
			}
			if seen.FD3 != stubPassword+"\n" {
				t.Errorf("descriptor %d = %q", passwordFD, seen.FD3)
			}
			self, err := exec.LookPath(os.Args[0])
			if err != nil {
				t.Fatal(err)
			}
			if seen.Args[0] != "-d" || seen.Args[1] != "3" || seen.Args[2] != self || seen.Args[5] != "-T" {
				t.Errorf("sshpass arguments start with %q; want the descriptor, the client and no terminal", seen.Args[:6])
			}
			if got := seen.Args[len(seen.Args)-1]; got != previewScript {
				t.Errorf("the remote command is not the fixed preview script: %q", got)
			}
			for _, text := range append(seen.Args, seen.Env...) {
				if strings.Contains(text, stubPassword) || strings.Contains(text, filepath.Base(path)) {
					t.Errorf("an argument or the environment carries the password or the path: %q", text)
				}
			}
			if seen := stubSeenBy(t, home, "keyscan"); strings.Contains(seen.FD3, stubPassword) {
				t.Errorf("ssh-keyscan inherited the password: %q", seen.FD3)
			}
		})
	}
}

// mkdir makes a directory of the test.
func mkdir(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(path, 0o700); err != nil {
		t.Fatal(err)
	}
}

// write makes a file of the test.
func write(t *testing.T, path string) {
	t.Helper()
	if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func contains(list []string, want string) bool {
	for _, item := range list {
		if item == want {
			return true
		}
	}
	return false
}

func envHas(list []string, name string) bool {
	for _, item := range list {
		if strings.HasPrefix(item, name+"=") {
			return true
		}
	}
	return false
}
