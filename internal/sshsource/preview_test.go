package sshsource

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

// listing is what the preview script writes for entries given as
// "type<TAB>name": each record ended by NUL.
func listing(entries ...string) []byte {
	var out bytes.Buffer
	for _, entry := range entries {
		out.WriteString(entry)
		out.WriteByte(0)
	}
	return out.Bytes()
}

// tenRecords is a full listing: ten files named 0 to 9.
func tenRecords() []string {
	records := make([]string, MaxPreviewEntries)
	for i := range records {
		records[i] = fmt.Sprintf("f\t%d", i)
	}
	return records
}

// tenEntries is what tenRecords parses to.
func tenEntries() []Entry {
	entries := make([]Entry, MaxPreviewEntries)
	for i := range entries {
		entries[i] = Entry{Name: fmt.Sprint(i), Kind: EntryFile}
	}
	return entries
}

// TestParsePreview is the reading of what the preview script writes: the
// name is data down to the last byte, and a listing is taken whole or not
// at all.
func TestParsePreview(t *testing.T) {
	tests := []struct {
		name    string
		out     []byte
		want    []Entry
		wantErr string
	}{
		{"nothing is an empty listing", nil, []Entry{}, ""},
		{"every type letter", listing("f\tfile", "d\tdir", "l\tlink", "c\tchar", "b\tblock", "p\tfifo", "s\tsocket", "D\tdoor", "?\tunknown"),
			[]Entry{{"file", EntryFile}, {"dir", EntryDir}, {"link", EntryLink}, {"char", EntryOther}, {"block", EntryOther},
				{"fifo", EntryOther}, {"socket", EntryOther}, {"door", EntryOther}, {"unknown", EntryOther}}, ""},
		{"names are data", listing("f\t.hidden", "d\tКаталог с пробелом и 'кавычкой'", "l\t\"q\" `x` $(id)", "f\tline1\nline2", "f\ttab\there", "f\t\xff\xfe", "f\t-n", "f\ta\\b", "f\t;|&<>"),
			[]Entry{{".hidden", EntryFile}, {"Каталог с пробелом и 'кавычкой'", EntryDir}, {"\"q\" `x` $(id)", EntryLink},
				{"line1\nline2", EntryFile}, {"tab\there", EntryFile}, {"\xff\xfe", EntryFile}, {"-n", EntryFile}, {"a\\b", EntryFile}, {";|&<>", EntryFile}}, ""},
		{"ten entries", listing(tenRecords()...), tenEntries(), ""},
		{"eleven entries", listing(append(tenRecords(), "f\t10")...), nil, "more than 10 entries"},
		{"ten entries and an empty eleventh", listing(append(tenRecords(), "")...), nil, "more than 10 entries"},
		{"a cut record", []byte("f\ta\x00d\tb"), nil, "the last entry is cut"},
		{"no tab", []byte("f.name\x00"), nil, "a type, a tab and a name"},
		{"no name", []byte("f\t\x00"), nil, "a type, a tab and a name"},
		{"no type", []byte("\tname\x00"), nil, "a type, a tab and a name"},
		{"a lone NUL", []byte("\x00"), nil, "a type, a tab and a name"},
		{"an unknown type", []byte("x\tname\x00"), nil, "the unknown type 'x'"},
		{"a dot", []byte("d\t.\x00"), nil, ". or .."},
		{"a dot-dot", []byte("d\t..\x00"), nil, ". or .."},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, err := parsePreview(test.out)
			if test.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), test.wantErr) {
					t.Fatalf("parsePreview = %v, %v; want it to say %q", got, err, test.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("parsePreview = %v", err)
			}
			if !slices.Equal(got, test.want) {
				t.Errorf("entries:\n got %q\nwant %q", got, test.want)
			}
		})
	}
}

// TestPreviewCommandCarriesNoPath is what the command that runs on the
// server must never hold: the path, the password, or anything of the
// source. The path is the standard input alone.
func TestPreviewCommandCarriesNoPath(t *testing.T) {
	path := "/home/backupuser/documents; rm -rf /"
	remote := previewCommand(path)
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
	if last := args[len(args)-1]; last != previewScript {
		t.Error("the remote command is not the fixed script")
	}
	if args[5] != "-T" {
		t.Errorf("the preview does not refuse a terminal on the server: %q", args[:6])
	}
	if remote.stdin != packDirectoryPath(path) || strings.Contains(remote.stdin, secret) {
		t.Errorf("the standard input = %q", remote.stdin)
	}
	// The script has no eval, and the path is used quoted or not at all.
	for _, forbidden := range []string{"eval", "$d ", "$(cd", "`"} {
		if strings.Contains(previewScript, forbidden) {
			t.Errorf("the script carries %q", forbidden)
		}
	}
	// Without a command the connection runs the fixed true, as before.
	if got := remoteCommandOf(connectRequest{}); got != "true" {
		t.Errorf("an empty command runs %q", got)
	}
}

// TestCheckPreviewRefusesPathBeforeAnything runs the preview with an
// invalid path over the fake layer: nothing runs.
func TestCheckPreviewRefusesPathBeforeAnything(t *testing.T) {
	f := newFakeSystem()
	opt := testOptions(t)
	record(t, opt.KnownHosts, allRecorded)
	_, err := checkPreviewWith(context.Background(), testSource(), "/home/backupuser/../x", nil, opt, f)
	if err == nil || !strings.Contains(err.Error(), ".. as a component") {
		t.Fatalf("error = %v", err)
	}
	if len(f.calls) != 0 {
		t.Errorf("a utility ran: %v", f.calls)
	}
}

// TestCheckPreviewOutcomes is the preview over the fake layer: the early
// outcomes are those of Check, the shared statuses those of
// CheckDirectory, and the listing is read by its own rules.
func TestCheckPreviewOutcomes(t *testing.T) {
	tests := []struct {
		name        string
		prepare     func(f *fakeSystem, kh string) *Consent
		wantStatus  Status
		wantEmpty   bool
		wantEntries []Entry
		wantReason  string
		wantErr     string
		wantCalls   string
	}{
		{name: "an unknown key waits for the confirmation, nothing is sent",
			prepare:    func(*fakeSystem, string) *Consent { return nil },
			wantStatus: UnknownKey, wantCalls: "scan"},
		{name: "a changed key is blocked",
			prepare: func(_ *fakeSystem, kh string) *Consent {
				record(t, kh, "192.168.0.234 "+lineB+"\n")
				return consentFor("192.168.0.234", allKeys...)
			},
			wantStatus: ChangedKey, wantCalls: "scan"},
		{name: "a directory with entries",
			prepare: func(f *fakeSystem, kh string) *Consent {
				record(t, kh, allRecorded)
				f.connectOut = utilityOutput{Status: dirOK, Stdout: listing("f\t.hidden", "d\tКаталог с пробелом")}
				return nil
			},
			wantStatus: OK, wantEntries: []Entry{{Name: ".hidden", Kind: EntryFile}, {Name: "Каталог с пробелом", Kind: EntryDir}},
			wantCalls: "scan connect"},
		{name: "an empty directory is a success and says so",
			prepare: func(f *fakeSystem, kh string) *Consent {
				record(t, kh, allRecorded)
				f.connectOut = utilityOutput{Status: dirOK}
				return nil
			},
			wantStatus: OK, wantEmpty: true, wantEntries: []Entry{}, wantCalls: "scan connect"},
		{name: "ten entries are the whole listing",
			prepare: func(f *fakeSystem, kh string) *Consent {
				record(t, kh, allRecorded)
				f.connectOut = utilityOutput{Status: dirOK, Stdout: listing(tenRecords()...)}
				return nil
			},
			wantStatus: OK, wantEntries: tenEntries(), wantCalls: "scan connect"},
		{name: "eleven entries are not a listing to show",
			prepare: func(f *fakeSystem, kh string) *Consent {
				record(t, kh, allRecorded)
				f.connectOut = utilityOutput{Status: dirOK, Stdout: listing(append(tenRecords(), "f\t10")...)}
				return nil
			},
			wantStatus: Failed, wantReason: "did not deliver the entries of the directory whole: more than 10 entries", wantCalls: "scan connect"},
		{name: "a cut record is not an entry",
			prepare: func(f *fakeSystem, kh string) *Consent {
				record(t, kh, allRecorded)
				f.connectOut = utilityOutput{Status: dirOK, Stdout: []byte("f\ta\x00d\tb")}
				return nil
			},
			wantStatus: Failed, wantReason: "did not deliver the entries of the directory whole: the last entry is cut", wantCalls: "scan connect"},
		{name: "a diagnosis without an entry is not an empty directory",
			prepare: func(f *fakeSystem, kh string) *Consent {
				record(t, kh, allRecorded)
				f.connectOut = utilityOutput{Status: dirCannotRead, Stderr: "find: '.': Permission denied\r\n"}
				return nil
			},
			wantStatus: Failed, wantReason: "cannot read the entries of the directory on the source: the login lacks the permission or the file system failed: find: '.': Permission denied",
			wantCalls: "scan connect"},
		{name: "a diagnosis after three entries fails the listing",
			prepare: func(f *fakeSystem, kh string) *Consent {
				record(t, kh, allRecorded)
				f.connectOut = utilityOutput{Status: dirCannotRead, Stdout: listing("f\ta", "f\tb", "d\tc"), Stderr: "find: fake: Input/output error\r\n"}
				return nil
			},
			wantStatus: Failed, wantReason: "cannot read the entries of the directory on the source", wantCalls: "scan connect"},
		{name: "a failed reader invalidates even ten records",
			prepare: func(f *fakeSystem, kh string) *Consent {
				record(t, kh, allRecorded)
				f.connectOut = utilityOutput{Status: dirCannotRead, Stdout: listing(tenRecords()...), Stderr: "find: 'standard output': Broken pipe\r\n"}
				return nil
			},
			wantStatus: Failed, wantReason: "cannot read", wantCalls: "scan connect"},
		{name: "the directory does not exist",
			prepare: func(f *fakeSystem, kh string) *Consent {
				record(t, kh, allRecorded)
				f.connectOut = utilityOutput{Status: dirNotFound, Stderr: "not-found\r\n"}
				return nil
			},
			wantStatus: Failed, wantReason: "the directory does not exist on the source", wantCalls: "scan connect"},
		{name: "the path is a file",
			prepare: func(f *fakeSystem, kh string) *Consent {
				record(t, kh, allRecorded)
				f.connectOut = utilityOutput{Status: dirNotDirectory, Stderr: "not-a-directory\r\n"}
				return nil
			},
			wantStatus: Failed, wantReason: "the path is not a directory on the source", wantCalls: "scan connect"},
		{name: "the directory cannot be entered",
			prepare: func(f *fakeSystem, kh string) *Consent {
				record(t, kh, allRecorded)
				f.connectOut = utilityOutput{Status: dirCannotEnter, Stderr: "cannot-enter\r\n"}
				return nil
			},
			wantStatus: Failed, wantReason: "cannot enter the directory", wantCalls: "scan connect"},
		{name: "find is unavailable",
			prepare: func(f *fakeSystem, kh string) *Consent {
				record(t, kh, allRecorded)
				f.connectOut = utilityOutput{Status: dirNoFind, Stderr: "find-no-printf\r\n"}
				return nil
			},
			wantStatus: Failed, wantReason: "find is unavailable on the source", wantCalls: "scan connect"},
		{name: "perl unavailable",
			prepare: func(f *fakeSystem, kh string) *Consent {
				record(t, kh, allRecorded)
				f.connectOut = utilityOutput{Status: dirNoPerl}
				return nil
			},
			wantStatus: Failed, wantReason: "perl is unavailable on the source",
			wantCalls: "scan connect"},
		{name: "the input of the script was not delivered",
			prepare: func(f *fakeSystem, kh string) *Consent {
				record(t, kh, allRecorded)
				f.connectOut = utilityOutput{Status: dirNoInput}
				return nil
			},
			wantStatus: Failed, wantReason: "could not deliver the path", wantCalls: "scan connect"},
		{name: "the wrong password is told from the listing",
			prepare: func(f *fakeSystem, kh string) *Consent {
				record(t, kh, allRecorded)
				f.connectOut = utilityOutput{Status: sshpassWrongPassword}
				return nil
			},
			wantStatus: Failed, wantReason: "authorization failed: the server rejected the password", wantCalls: "scan connect"},
		{name: "the connection failed",
			prepare: func(f *fakeSystem, kh string) *Consent {
				record(t, kh, allRecorded)
				f.connectOut = utilityOutput{Status: sshFailure, Stderr: "ssh: connect to host 192.168.0.234 port 22: Connection refused"}
				return nil
			},
			wantStatus: Failed, wantReason: "connection failed", wantCalls: "scan connect"},
		{name: "the host key changed during the connection",
			prepare: func(f *fakeSystem, kh string) *Consent {
				record(t, kh, allRecorded)
				f.connectOut = utilityOutput{Status: sshFailure, Stderr: "Host key verification failed."}
				return nil
			},
			wantStatus: ChangedKey, wantReason: "host key verification failed", wantCalls: "scan connect"},
		{name: "not Linux",
			prepare: func(f *fakeSystem, _ string) *Consent { f.unsup = true; return nil },
			wantErr: "available on Linux only", wantCalls: ""},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			f := newFakeSystem()
			opt := testOptions(t)
			consent := test.prepare(f, opt.KnownHosts)
			preview, err := checkPreviewWith(context.Background(), testSource(), "/home/backupuser/documents", consent, opt, f)
			if test.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), test.wantErr) {
					t.Fatalf("error = %v; want it to say %q", err, test.wantErr)
				}
			} else if err != nil {
				t.Fatalf("error = %v", err)
			}
			result := preview.Result
			if result.Status != test.wantStatus || result.OK != (test.wantStatus == OK) || result.Empty != test.wantEmpty {
				t.Errorf("status = %q, OK = %v, Empty = %v; want %q, %v, %v", result.Status, result.OK, result.Empty, test.wantStatus, test.wantStatus == OK, test.wantEmpty)
			}
			if !slices.Equal(preview.Entries, test.wantEntries) {
				t.Errorf("entries:\n got %q\nwant %q", preview.Entries, test.wantEntries)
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

// TestPreviewDirectoryOnThisHost refuses the preview where the layer
// refuses it.
func TestPreviewDirectoryOnThisHost(t *testing.T) {
	if runtime.GOOS == "linux" {
		t.Skip("the Linux layer is exercised with stub utilities in system_linux_test.go")
	}
	if _, err := PreviewDirectory(context.Background(), testSource(), "/home/backupuser/documents", nil); !errors.Is(err, ErrUnsupported) {
		t.Errorf("PreviewDirectory = %v; want ErrUnsupported", err)
	}
	if _, err := PreviewDirectory(context.Background(), testSource(), "relative", nil); err == nil || !strings.Contains(err.Error(), "not absolute") {
		t.Errorf("PreviewDirectory with a relative path = %v", err)
	}
	if _, err := PreviewDirectory(nil, testSource(), "/", nil); err == nil || err.Error() != "sshsource: nil context" {
		t.Errorf("PreviewDirectory with a nil context = %v", err)
	}
}

// TestCheckPreviewContext is the deadline of the whole preview: the context
// ends it wherever it is, and the error says so.
func TestCheckPreviewContext(t *testing.T) {
	f := newFakeSystem()
	opt := testOptions(t)
	record(t, opt.KnownHosts, allRecorded)
	f.connectErr = context.DeadlineExceeded
	preview, err := checkPreviewWith(context.Background(), testSource(), "/", nil, opt, f)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("connection ended with the context: error = %v", err)
	}
	if preview.OK || preview.Entries != nil {
		t.Errorf("a preview that could not run = %+v", preview)
	}
	if len(f.calls) != 2 || f.request.Command != previewScript || f.request.Stdin != "1\n/\n" || !f.request.NoTTY {
		t.Errorf("calls = %q, request = %+v", f.calls, f.request)
	}
}

// runPreviewScript runs the preview script under sh as the server would run
// it: the path packed into the standard input, the given environment alone.
func runPreviewScript(t *testing.T, sh, path string, env []string) (code int, out []byte, stderr string) {
	t.Helper()
	remote := previewCommand(path)
	cmd := exec.Command(sh, "-c", remote.command)
	cmd.Env = env
	cmd.Stdin = strings.NewReader(remote.stdin)
	var outBuf, errBuf bytes.Buffer
	cmd.Stdout, cmd.Stderr = &outBuf, &errBuf
	err := cmd.Run()
	if err != nil {
		var exit *exec.ExitError
		if !errors.As(err, &exit) {
			t.Fatal(err)
		}
		code = exit.ExitCode()
	}
	return code, outBuf.Bytes(), errBuf.String()
}

// TestPreviewScriptRuns is the preview script itself, run by a real sh over
// real directories: the path goes in through the standard input exactly as
// packDirectoryPath writes it, the entries come out as the Go side reads
// them, in the order of the file system, and the status is the one the Go
// side expects. The directories are made here, and nothing in them is
// changed by the script.
func TestPreviewScriptRuns(t *testing.T) {
	sh := shPath(t)
	root := t.TempDir()
	env := []string{"PATH=" + filepath.Join(root, "no-bin") + ":/usr/bin:/bin", "LC_ALL=C"}

	// Ten entries of every kind of name and element: the bound itself.
	tricky := filepath.Join(root, "Каталог с пробелом и 'кавычкой'")
	makeDir(t, tricky)
	makeFile(t, filepath.Join(tricky, ".hidden"))
	makeDir(t, filepath.Join(tricky, ".hidden-dir"))
	makeFile(t, filepath.Join(tricky, "a b.txt"))
	makeFile(t, filepath.Join(tricky, "line1\nline2"))
	makeFile(t, filepath.Join(tricky, "tab\there"))
	makeFile(t, filepath.Join(tricky, `дамаск Отчёт "q" 'it'`))
	makeLink(t, ".hidden-dir", filepath.Join(tricky, "link-to-dir"))
	makeLink(t, "a b.txt", filepath.Join(tricky, "link-to-file"))
	makeLink(t, "nowhere", filepath.Join(tricky, "dangling"))
	makeFifo(t, filepath.Join(tricky, "pipe"))

	// More entries than the bound, hidden ones among them.
	many := filepath.Join(root, "many")
	makeDir(t, many)
	for i := 0; i < 20; i++ {
		makeFile(t, filepath.Join(many, fmt.Sprintf("f%02d", i)))
	}
	for i := 0; i < 8; i++ {
		makeFile(t, filepath.Join(many, fmt.Sprintf(".h%02d", i)))
	}

	empty := filepath.Join(root, "пустой")
	makeDir(t, empty)
	file := filepath.Join(root, "a-file")
	makeFile(t, file)

	for _, test := range []struct {
		name     string
		path     string
		wantCode int
		wantErr  string
	}{
		{"ten entries of every kind of name are all returned", tricky, dirOK, ""},
		{"more than ten entries end at ten", many, dirOK, ""},
		{"an empty directory is a success with nothing", empty, dirOK, ""},
		{"a directory of directories", root, dirOK, ""},
		{"a file", file, dirNotDirectory, "not-a-directory"},
		{"nothing of that name", filepath.Join(root, "nope"), dirNotFound, "not-found"},
	} {
		t.Run(test.name, func(t *testing.T) {
			code, out, stderr := runPreviewScript(t, sh, test.path, env)
			if code != test.wantCode {
				t.Errorf("status = %d; want %d (stdout %q, stderr %q)", code, test.wantCode, out, stderr)
			}
			if !strings.Contains(stderr, test.wantErr) {
				t.Errorf("stderr = %q; want it to say %q", stderr, test.wantErr)
			}
			entries, err := parsePreview(out)
			if err != nil {
				t.Fatalf("the listing does not read back: %v (stdout %q)", err, out)
			}
			if test.wantCode != dirOK {
				if len(entries) != 0 {
					t.Errorf("entries %q came with the status %d", entries, code)
				}
				return
			}
			if want := firstEntries(t, test.path); !slices.Equal(entries, want) {
				t.Errorf("entries:\n got %q\nwant %q", entries, want)
			}
			if test.path == tricky {
				if len(entries) != MaxPreviewEntries {
					t.Fatalf("%d entries of ten; want all of them", len(entries))
				}
				kinds := make(map[string]EntryKind, len(entries))
				for _, entry := range entries {
					kinds[entry.Name] = entry.Kind
				}
				for name, want := range map[string]EntryKind{
					".hidden": EntryFile, ".hidden-dir": EntryDir, "a b.txt": EntryFile, "line1\nline2": EntryFile,
					"tab\there": EntryFile, `дамаск Отчёт "q" 'it'`: EntryFile, "link-to-dir": EntryLink,
					"link-to-file": EntryLink, "dangling": EntryLink, "pipe": EntryOther,
				} {
					if kinds[name] != want {
						t.Errorf("%q is %q; want %q", name, kinds[name], want)
					}
				}
			}
		})
	}

	// A directory that cannot be entered, and one that cannot be read: the
	// second is not an empty one.
	closed := filepath.Join(root, "closed")
	makeDir(t, closed)
	unreadable := filepath.Join(root, "unreadable")
	makeDir(t, unreadable)
	makeFile(t, filepath.Join(unreadable, "hidden-from-the-listing"))
	t.Run("a directory that cannot be entered", func(t *testing.T) {
		skipRoot(t)
		chmod(t, closed, 0o000)
		t.Cleanup(func() { os.Chmod(closed, 0o700) })
		code, out, stderr := runPreviewScript(t, sh, closed, env)
		if code != dirCannotEnter || len(out) != 0 || !strings.Contains(stderr, "cannot-enter") {
			t.Errorf("status = %d, stdout %q, stderr %q; want %d and cannot-enter", code, out, stderr, dirCannotEnter)
		}
	})
	t.Run("a directory that cannot be read is not an empty one", func(t *testing.T) {
		skipRoot(t)
		chmod(t, unreadable, 0o111)
		t.Cleanup(func() { os.Chmod(unreadable, 0o700) })
		code, out, stderr := runPreviewScript(t, sh, unreadable, env)
		if code != dirCannotRead || len(out) != 0 || !strings.Contains(stderr, "Permission denied") {
			t.Errorf("status = %d, stdout %q, stderr %q; want %d and the diagnosis of find", code, out, stderr, dirCannotRead)
		}
	})

	// The script wrote nothing on the server: the entries are as they were.
	if entries, _ := os.ReadDir(tricky); len(entries) != MaxPreviewEntries {
		t.Errorf("the directory has %d entries after the preview; want %d", len(entries), MaxPreviewEntries)
	}
	if entries, _ := os.ReadDir(many); len(entries) != 28 {
		t.Errorf("the directory has %d entries after the preview; want 28", len(entries))
	}
}

func TestPreviewScriptWithStubs(t *testing.T) {
	sh := shPath(t)
	bin := t.TempDir()
	env := []string{"PATH=" + bin}
	code, out, _ := runPreviewScript(t, sh, bin, env)
	if code != dirNoPerl || len(out) != 0 {
		t.Fatalf("missing perl: %d %q", code, out)
	}
	makeExecutable(t, filepath.Join(bin, "perl"), "#!/bin/sh\nkill -TERM $$\n")
	code, out, _ = runPreviewScript(t, sh, bin, env)
	if code != dirCannotRead || len(out) != 0 {
		t.Fatalf("terminated reader: %d %q", code, out)
	}
}

// TestPreviewScriptRefusesBadInput is the script given what
// PreviewDirectory would never write: it ends with its own status and runs
// nothing of the path.
func TestPreviewScriptRefusesBadInput(t *testing.T) {
	sh := shPath(t)
	for _, test := range []struct {
		name  string
		stdin string
	}{
		{"nothing", ""},
		{"a count that is not a number", "x\n/home\n"},
		{"fewer lines than the count", "3\n/ho\n/me\n"},
	} {
		t.Run(test.name, func(t *testing.T) {
			cmd := exec.Command(sh, "-c", previewScript)
			cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "LC_ALL=C"}
			cmd.Stdin = strings.NewReader(test.stdin)
			var out bytes.Buffer
			cmd.Stdout = &out
			err := cmd.Run()
			code := 0
			if err != nil {
				var exit *exec.ExitError
				if !errors.As(err, &exit) {
					t.Fatal(err)
				}
				code = exit.ExitCode()
			}
			if code != dirNoInput || out.Len() != 0 {
				t.Errorf("status = %d, stdout %q; want %d and nothing", code, out.Bytes(), dirNoInput)
			}
		})
	}
}

func skipRoot(t *testing.T) {
	t.Helper()
	if os.Getuid() == 0 { // root enters and reads anything
		t.Skip("root is not refused a directory")
	}
}

// chmod changes the mode of a path of the test.
func chmod(t *testing.T, path string, mode os.FileMode) {
	t.Helper()
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
}

// makeDir makes a directory of the test.
func makeDir(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(path, 0o700); err != nil {
		t.Fatal(err)
	}
}

// makeFile makes a file of the test.
func makeFile(t *testing.T, path string) {
	t.Helper()
	if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
}

// makeExecutable makes a script of the test.
func makeExecutable(t *testing.T, path, text string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(text), 0o700); err != nil {
		t.Fatal(err)
	}
}

// makeLink makes a symbolic link of the test, to a target that need not
// exist.
func makeLink(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
}

// makeFifo makes a FIFO of the test, with the utility of the host.
func makeFifo(t *testing.T, path string) {
	t.Helper()
	if out, err := exec.Command("mkfifo", path).CombinedOutput(); err != nil {
		t.Fatalf("mkfifo: %v: %s", err, out)
	}
}

// firstEntries is what a preview of the directory must return: its entries
// in the order the file system gives them, without . and .., at most ten,
// each with the kind lstat reports, a symbolic link not followed.
func firstEntries(t *testing.T, path string) []Entry {
	t.Helper()
	dir, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	names, err := dir.Readdirnames(-1)
	if err != nil {
		t.Fatal(err)
	}
	entries := []Entry{}
	for _, name := range names {
		if name == "." || name == ".." {
			continue
		}
		if len(entries) == MaxPreviewEntries {
			break
		}
		info, err := os.Lstat(filepath.Join(path, name))
		if err != nil {
			t.Fatal(err)
		}
		entries = append(entries, Entry{Name: name, Kind: lstatKind(info)})
	}
	return entries
}

// lstatKind is the kind of an entry as lstat sees it.
func lstatKind(info fs.FileInfo) EntryKind {
	switch {
	case info.Mode()&os.ModeSymlink != 0:
		return EntryLink
	case info.IsDir():
		return EntryDir
	case info.Mode().IsRegular():
		return EntryFile
	}
	return EntryOther
}
