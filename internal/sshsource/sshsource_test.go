package sshsource

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

// secret is the password of the synthetic source. It is no real password,
// and it must stay out of every result and error.
const secret = "hunter2 secret"

const (
	allRecorded   = "192.168.0.234 " + lineC + "\n192.168.0.234 " + lineA + "\n192.168.0.234 " + lineD + "\n"
	allConsented  = allRecorded
	bracketRecord = "[192.168.0.234]:2222 " + lineC + "\n[192.168.0.234]:2222 " + lineA + "\n[192.168.0.234]:2222 " + lineD + "\n"
)

var allKeys = []Key{{"ecdsa-sha2-nistp256", fpC}, {"ssh-ed25519", fpA}, {"ssh-rsa", fpD}}

// fakeSystem is the two utilities over a synthetic server: what they write
// is scripted, every call is recorded, and every step can be made to fail.
type fakeSystem struct {
	unsup      bool
	scanOut    utilityOutput // what ssh-keyscan writes
	scanErr    error
	connectOut utilityOutput // how sshpass ends
	connectErr error

	calls   []string
	scanned string         // host, port and timeout of the last scan
	request connectRequest // the last connection as asked
}

func newFakeSystem() *fakeSystem {
	return &fakeSystem{scanOut: utilityOutput{Stdout: []byte(scanOutput)}}
}

func (f *fakeSystem) supported() error {
	if f.unsup {
		return ErrUnsupported
	}
	return nil
}

func (f *fakeSystem) scan(_ context.Context, host string, port int, timeout time.Duration) (utilityOutput, error) {
	f.calls = append(f.calls, "scan")
	f.scanned = fmt.Sprintf("%s:%d %s", host, port, timeout)
	return f.scanOut, f.scanErr
}

func (f *fakeSystem) connect(_ context.Context, req connectRequest) (utilityOutput, error) {
	f.calls = append(f.calls, "connect")
	f.request = req
	return f.connectOut, f.connectErr
}

func testSource() Source {
	return Source{Host: "192.168.0.234", Login: "backupuser", Password: secret}
}

func testOptions(t *testing.T) Options {
	t.Helper()
	return Options{KnownHosts: filepath.Join(t.TempDir(), "known_hosts")}
}

// record writes known_hosts before the check.
func record(t *testing.T, path, text string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

func consentFor(address string, keys ...Key) *Consent {
	return &Consent{Address: address, Keys: keys}
}

func keysOf(typ, fingerprint string) Key { return Key{Type: typ, SHA256: fingerprint} }

func TestCheck(t *testing.T) {
	tests := []checkCase{
		{name: "first connection: the keys wait for the confirmation, nothing is written, no password is sent",
			prepare:    func(_ *fakeSystem, _ *Options, _ *Source, _ string) *Consent { return nil },
			wantStatus: UnknownKey, wantKeys: allKeys, wantReason: "confirm their type and SHA256 fingerprint",
			wantCalls: "scan"},
		{name: "confirmed: the keys are recorded and the connection is made",
			prepare: func(_ *fakeSystem, _ *Options, _ *Source, _ string) *Consent {
				return consentFor("192.168.0.234", allKeys...)
			},
			wantStatus: OK, wantFile: allConsented, wantCalls: "scan connect"},
		{name: "a consent for another address confirms nothing",
			prepare: func(_ *fakeSystem, _ *Options, _ *Source, _ string) *Consent {
				return consentFor("[192.168.0.234]:2222", allKeys...)
			},
			wantStatus: UnknownKey, wantKeys: allKeys, wantCalls: "scan"},
		{name: "a consent for some of the keys confirms nothing",
			prepare: func(_ *fakeSystem, _ *Options, _ *Source, _ string) *Consent {
				return consentFor("192.168.0.234", allKeys[:2]...)
			},
			wantStatus: UnknownKey, wantKeys: allKeys, wantCalls: "scan"},
		{name: "a consent naming a key the server does not offer confirms nothing",
			prepare: func(_ *fakeSystem, _ *Options, _ *Source, _ string) *Consent {
				return consentFor("192.168.0.234", append(append([]Key{}, allKeys...), keysOf("ssh-ed25519", fpB))...)
			},
			wantStatus: UnknownKey, wantKeys: allKeys, wantCalls: "scan"},
		{name: "a consent with a key twice confirms nothing",
			prepare: func(_ *fakeSystem, _ *Options, _ *Source, _ string) *Consent {
				return consentFor("192.168.0.234", allKeys[0], allKeys[1], allKeys[1])
			},
			wantStatus: UnknownKey, wantKeys: allKeys, wantCalls: "scan"},

		{name: "recorded keys need no consent and the file does not change",
			prepare: func(_ *fakeSystem, _ *Options, _ *Source, kh string) *Consent {
				record(t, kh, allRecorded)
				return nil
			},
			wantStatus: OK, wantFile: allRecorded, wantCalls: "scan connect"},
		{name: "a consent is ignored when every key is recorded",
			prepare: func(_ *fakeSystem, _ *Options, _ *Source, kh string) *Consent {
				record(t, kh, allRecorded)
				return consentFor("192.168.0.234", allKeys...)
			},
			wantStatus: OK, wantFile: allRecorded, wantCalls: "scan connect"},
		{name: "hashed records and records under another name are records",
			prepare: func(_ *fakeSystem, _ *Options, _ *Source, kh string) *Consent {
				record(t, kh, hashedHost+" "+lineA+"\ndebian.lan,192.168.0.234 "+lineC+"\n192.168.0.234 "+lineD+"\n")
				return nil
			},
			wantStatus: OK, wantFile: hashedHost + " " + lineA + "\ndebian.lan,192.168.0.234 " + lineC + "\n192.168.0.234 " + lineD + "\n",
			wantCalls: "scan connect"},
		{name: "a record for another port is not a record",
			prepare: func(_ *fakeSystem, _ *Options, _ *Source, kh string) *Consent {
				record(t, kh, bracketRecord)
				return nil
			},
			wantStatus: UnknownKey, wantKeys: allKeys, wantFile: bracketRecord, wantCalls: "scan"},

		{name: "a changed key is blocked, with the confirmation of the new one",
			prepare: func(_ *fakeSystem, _ *Options, _ *Source, kh string) *Consent {
				record(t, kh, "192.168.0.234 "+lineB+"\n192.168.0.234 "+lineC+"\n192.168.0.234 "+lineD+"\n")
				return consentFor("192.168.0.234", allKeys...)
			},
			wantStatus: ChangedKey, wantKeys: []Key{keysOf("ssh-ed25519", fpA)}, wantKnown: []Key{keysOf("ssh-ed25519", fpB)},
			wantReason:  "the ssh-ed25519 key differs from the one recorded in known_hosts; the connection is blocked",
			wantCommand: "ssh-keygen -R 192.168.0.234",
			wantFile:    "192.168.0.234 " + lineB + "\n192.168.0.234 " + lineC + "\n192.168.0.234 " + lineD + "\n",
			wantCalls:   "scan"},
		{name: "a changed key blocks the whole connection, new types included",
			prepare: func(_ *fakeSystem, _ *Options, _ *Source, kh string) *Consent {
				record(t, kh, "192.168.0.234 "+lineB+"\n")
				return consentFor("192.168.0.234", allKeys...)
			},
			wantStatus: ChangedKey, wantKeys: []Key{keysOf("ssh-ed25519", fpA)}, wantKnown: []Key{keysOf("ssh-ed25519", fpB)},
			wantCommand: "ssh-keygen -R 192.168.0.234", wantFile: "192.168.0.234 " + lineB + "\n",
			wantCalls: "scan"},
		{name: "a revoked key is blocked without a confirmation",
			prepare: func(_ *fakeSystem, _ *Options, _ *Source, kh string) *Consent {
				record(t, kh, "@revoked 192.168.0.234 "+lineD+"\n192.168.0.234 "+lineA+"\n192.168.0.234 "+lineC+"\n")
				return nil
			},
			wantStatus: ChangedKey, wantKeys: []Key{keysOf("ssh-rsa", fpD)}, wantKnown: nil,
			wantReason:  "the ssh-rsa key is revoked in known_hosts; the connection is blocked",
			wantCommand: "ssh-keygen -R 192.168.0.234",
			wantFile:    "@revoked 192.168.0.234 " + lineD + "\n192.168.0.234 " + lineA + "\n192.168.0.234 " + lineC + "\n",
			wantCalls:   "scan"},
		{name: "another port: the record, the address and the command are the bracketed forms",
			prepare: func(_ *fakeSystem, _ *Options, src *Source, kh string) *Consent {
				src.Port = 2222
				record(t, kh, "[192.168.0.234]:2222 "+lineB+"\n")
				return nil
			},
			wantStatus: ChangedKey, wantKeys: []Key{keysOf("ssh-ed25519", fpA)}, wantKnown: []Key{keysOf("ssh-ed25519", fpB)},
			wantCommand: "ssh-keygen -R '[192.168.0.234]:2222'",
			wantFile:    "[192.168.0.234]:2222 " + lineB + "\n",
			wantCalls:   "scan"},
		{name: "another port: a confirmed key is recorded under the bracketed form",
			prepare: func(f *fakeSystem, opt *Options, src *Source, _ string) *Consent {
				src.Port = 2222
				f.scanOut.Stdout = []byte("[192.168.0.234]:2222 " + lineA + "\n")
				opt.ConnectTimeout = 3 * time.Second
				return consentFor("[192.168.0.234]:2222", keysOf("ssh-ed25519", fpA))
			},
			wantStatus: OK, wantFile: "[192.168.0.234]:2222 " + lineA + "\n", wantCalls: "scan connect"},
		{name: "a new type next to recorded ones is confirmed alone and added",
			prepare: func(_ *fakeSystem, _ *Options, _ *Source, kh string) *Consent {
				record(t, kh, "192.168.0.234 "+lineA+"\n192.168.0.234 "+lineD+"\n")
				return consentFor("192.168.0.234", keysOf("ecdsa-sha2-nistp256", fpC))
			},
			wantStatus: OK, wantFile: "192.168.0.234 " + lineA + "\n192.168.0.234 " + lineD + "\n192.168.0.234 " + lineC + "\n",
			wantCalls: "scan connect"},
		{name: "a new type next to recorded ones waits for its own confirmation",
			prepare: func(_ *fakeSystem, _ *Options, _ *Source, kh string) *Consent {
				record(t, kh, "192.168.0.234 "+lineA+"\n192.168.0.234 "+lineD+"\n")
				return nil
			},
			wantStatus: UnknownKey, wantKeys: []Key{keysOf("ecdsa-sha2-nistp256", fpC)},
			wantFile:  "192.168.0.234 " + lineA + "\n192.168.0.234 " + lineD + "\n",
			wantCalls: "scan"},

		{name: "the server offers no key",
			prepare: func(f *fakeSystem, _ *Options, _ *Source, kh string) *Consent {
				record(t, kh, allRecorded)
				f.scanOut = utilityOutput{Stdout: []byte("# 192.168.0.234:22 SSH-2.0-OpenSSH_9.9\n"), Status: 1, Stderr: "192.168.0.234:22: Connection refused"}
				return nil
			},
			wantStatus: Failed, wantReason: "cannot obtain the host keys: ssh-keyscan returned none (exit status 1): 192.168.0.234:22: Connection refused",
			wantFile: allRecorded, wantCalls: "scan"},
		{name: "keyscan output that is not a key is an error",
			prepare: func(f *fakeSystem, _ *Options, _ *Source, _ string) *Consent {
				f.scanOut = utilityOutput{Stdout: []byte("garbage\n")}
				return nil
			},
			wantErr: "ssh-keyscan 192.168.0.234: returned a line without a host, a type and a key", wantCalls: "scan"},

		{name: "wrong password",
			prepare: func(f *fakeSystem, _ *Options, _ *Source, kh string) *Consent {
				record(t, kh, allRecorded)
				f.connectOut = utilityOutput{Status: sshpassWrongPassword, Stderr: "SSHPASS: detected prompt, again. Wrong password. Terminating.\r\n"}
				return nil
			},
			wantStatus: Failed, wantReason: "authorization failed: the server rejected the password of backupuser",
			wantFile: allRecorded, wantCalls: "scan connect"},
		{name: "the server does not accept the password at all",
			prepare: func(f *fakeSystem, _ *Options, _ *Source, kh string) *Consent {
				record(t, kh, allRecorded)
				f.connectOut = utilityOutput{Status: sshFailure, Stderr: "Permission denied (publickey).\r\n"}
				return nil
			},
			wantStatus: Failed, wantReason: "authorization failed: the server did not accept the password of backupuser",
			wantFile: allRecorded, wantCalls: "scan connect"},
		{name: "unreachable",
			prepare: func(f *fakeSystem, _ *Options, _ *Source, kh string) *Consent {
				record(t, kh, allRecorded)
				f.connectOut = utilityOutput{Status: sshFailure, Stderr: "ssh: connect to host 192.168.0.234 port 22: Connection refused\r\n"}
				return nil
			},
			wantStatus: Failed,
			wantReason: "connection failed: ssh: connect to host 192.168.0.234 port 22: Connection refused",
			wantFile:   allRecorded, wantCalls: "scan connect"},
		{name: "a key other than the confirmed one during the connection",
			prepare: func(f *fakeSystem, _ *Options, _ *Source, kh string) *Consent {
				record(t, kh, allRecorded)
				f.connectOut = utilityOutput{Status: sshFailure, Stderr: "Host key verification failed.\r\n"}
				return nil
			},
			wantStatus: ChangedKey, wantReason: "host key verification failed: the key offered during the connection is not recorded in known_hosts",
			wantCommand: "ssh-keygen -R 192.168.0.234", wantFile: allRecorded, wantCalls: "scan connect"},
		{name: "sshpass refuses the host key itself",
			prepare: func(f *fakeSystem, _ *Options, _ *Source, kh string) *Consent {
				record(t, kh, allRecorded)
				f.connectOut = utilityOutput{Status: sshpassHostKeyChanged}
				return nil
			},
			wantStatus: ChangedKey, wantReason: "host key verification failed", wantCommand: "ssh-keygen -R 192.168.0.234",
			wantFile: allRecorded, wantCalls: "scan connect"},
		{name: "sshpass fails on its own",
			prepare: func(f *fakeSystem, _ *Options, _ *Source, kh string) *Consent {
				record(t, kh, allRecorded)
				f.connectOut = utilityOutput{Status: 4, Stderr: "SSHPASS: unrecognized prompt\r\n\r\nmore"}
				return nil
			},
			wantStatus: Failed, wantReason: "sshpass ended with status 4: SSHPASS: unrecognized prompt more",
			wantFile: allRecorded, wantCalls: "scan connect"},
		{name: "the remote command fails",
			prepare: func(f *fakeSystem, _ *Options, _ *Source, kh string) *Consent {
				record(t, kh, allRecorded)
				f.connectOut = utilityOutput{Status: 1}
				return nil
			},
			wantStatus: Failed, wantReason: "sshpass ended with status 1", wantFile: allRecorded, wantCalls: "scan connect"},
		{name: "terminated by a signal",
			prepare: func(f *fakeSystem, _ *Options, _ *Source, kh string) *Consent {
				record(t, kh, allRecorded)
				f.connectOut = utilityOutput{Status: -1}
				return nil
			},
			wantStatus: Failed, wantReason: "sshpass was terminated by a signal", wantFile: allRecorded, wantCalls: "scan connect"},
		{name: "the scan cannot run",
			prepare: func(f *fakeSystem, _ *Options, _ *Source, _ string) *Consent {
				f.scanErr = errors.New("cannot run /usr/bin/ssh-keyscan: permission denied")
				return nil
			},
			wantErr: "cannot run /usr/bin/ssh-keyscan: permission denied", wantCalls: "scan"},
		{name: "the connection cannot run: the confirmed keys stay recorded",
			prepare: func(f *fakeSystem, _ *Options, _ *Source, _ string) *Consent {
				f.connectErr = errors.New("cannot run /usr/bin/sshpass: permission denied")
				return consentFor("192.168.0.234", allKeys...)
			},
			wantErr: "cannot run /usr/bin/sshpass: permission denied", wantFile: allConsented, wantCalls: "scan connect"},
		{name: "known_hosts cannot be read",
			prepare: func(_ *fakeSystem, opt *Options, _ *Source, _ string) *Consent {
				opt.KnownHosts = t.TempDir() // a directory in place of the file
				return nil
			},
			wantErr: "sshsource:", wantCalls: ""},
		{name: "not Linux",
			prepare: func(f *fakeSystem, _ *Options, _ *Source, _ string) *Consent {
				f.unsup = true
				return nil
			},
			wantErr: "available on Linux only", wantCalls: ""},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			f := newFakeSystem()
			opt := testOptions(t)
			src := testSource()
			consent := test.prepare(f, &opt, &src, opt.KnownHosts)
			result, err := checkWith(context.Background(), src, consent, opt, f)
			checkOutcome(t, test, result, err, f, opt, src)
		})
	}
}

// checkCase is one scripted check and what it must end in.
type checkCase struct {
	name string
	// prepare changes the synthetic server, the options and the source;
	// it returns the consent the check is given.
	prepare     func(f *fakeSystem, opt *Options, src *Source, kh string) *Consent
	wantStatus  Status
	wantKeys    []Key
	wantKnown   []Key
	wantReason  string
	wantErr     string
	wantFile    string // the known_hosts after the check; "" when it must not exist
	wantCalls   string
	wantCommand string
}

func checkOutcome(t *testing.T, want checkCase, result Result, err error, f *fakeSystem, opt Options, src Source) {
	t.Helper()
	if want.wantErr != "" {
		if err == nil || !strings.Contains(err.Error(), want.wantErr) {
			t.Fatalf("error = %v; want it to say %q", err, want.wantErr)
		}
	} else if err != nil {
		t.Fatalf("error = %v", err)
	}
	if result.Status != want.wantStatus || result.OK != (want.wantStatus == OK) {
		t.Errorf("status = %q, OK = %v; want %q", result.Status, result.OK, want.wantStatus)
	}
	if want.wantErr == "" {
		if wantAddress := address("192.168.0.234", portOf(src.Port)); result.Address != wantAddress {
			t.Errorf("address = %q; want %q", result.Address, wantAddress)
		}
	}
	if want.wantKeys != nil && fmt.Sprint(result.Keys) != fmt.Sprint(want.wantKeys) {
		t.Errorf("keys = %v; want %v", result.Keys, want.wantKeys)
	}
	if want.wantKnown != nil && fmt.Sprint(result.Recorded) != fmt.Sprint(want.wantKnown) {
		t.Errorf("recorded = %v; want %v", result.Recorded, want.wantKnown)
	}
	if want.wantReason != "" && !strings.Contains(result.Reason, want.wantReason) {
		t.Errorf("reason = %q; want it to say %q", result.Reason, want.wantReason)
	}
	if result.RemoveCommand != want.wantCommand {
		t.Errorf("remove command = %q; want %q", result.RemoveCommand, want.wantCommand)
	}
	if got := strings.Join(f.calls, " "); got != want.wantCalls {
		t.Errorf("calls = %q; want %q", got, want.wantCalls)
	}
	if got, _ := os.ReadFile(opt.KnownHosts); string(got) != want.wantFile {
		t.Errorf("known_hosts = %q; want %q", got, want.wantFile)
	}
	// The password reaches the connection and nothing else.
	if strings.Contains(fmt.Sprintf("%+v %#v %v %v", result, result, err, err), secret) {
		t.Errorf("the password is in the result or the error")
	}
	if strings.Contains(fmt.Sprintf("%v %+v %#v %s", src, src, src, src), secret) {
		t.Errorf("formatting the source shows the password")
	}
	if len(f.calls) == 2 {
		want := connectRequest{Host: "192.168.0.234", Port: src.Port, Login: "backupuser", Password: secret,
			KnownHosts: opt.KnownHosts, Timeout: DefaultConnectTimeout}
		if src.Port == 0 {
			want.Port = DefaultPort
		}
		if opt.ConnectTimeout != 0 {
			want.Timeout = opt.ConnectTimeout
		}
		if f.request != want {
			t.Errorf("connection request = %+v; want %+v", f.request, want)
		}
		if f.scanned != fmt.Sprintf("192.168.0.234:%d %s", want.Port, want.Timeout) {
			t.Errorf("scan = %q", f.scanned)
		}
	}
}

func TestSourceValidation(t *testing.T) {
	bad := []struct {
		name   string
		change func(s *Source)
		want   string
	}{
		{"no host", func(s *Source) { s.Host = "" }, "is not an IPv4 address"},
		{"a name", func(s *Source) { s.Host = "debian.lan" }, "is not an IPv4 address"},
		{"IPv6", func(s *Source) { s.Host = "fe80::1" }, "is not an IPv4 address"},
		{"a port in the host", func(s *Source) { s.Host = "192.168.0.234:22" }, "is not an IPv4 address"},
		{"a prefix", func(s *Source) { s.Host = "192.168.0.234/24" }, "is not an IPv4 address"},
		{"an octet too many", func(s *Source) { s.Host = "256.1.1.1" }, "is not an IPv4 address"},
		{"leading zeros", func(s *Source) { s.Host = "0192.168.0.1" }, "is not an IPv4 address"},
		{"spaces", func(s *Source) { s.Host = " 192.168.0.234" }, "is not an IPv4 address"},
		{"an option", func(s *Source) { s.Host = "-oProxyCommand=x" }, "is not an IPv4 address"},
		{"port below the range", func(s *Source) { s.Port = -1 }, "port -1 is neither"},
		{"port above the range", func(s *Source) { s.Port = 65536 }, "port 65536 is neither"},
		{"port far above", func(s *Source) { s.Port = 100000 }, "port 100000 is neither"},
		{"no login", func(s *Source) { s.Login = "" }, "is not a valid login"},
		{"an option as login", func(s *Source) { s.Login = "-backupuser" }, "is not a valid login"},
		{"a dot as first character", func(s *Source) { s.Login = ".backupuser" }, "is not a valid login"},
		{"a digit as first character", func(s *Source) { s.Login = "1backupuser" }, "is not a valid login"},
		{"login with an address", func(s *Source) { s.Login = "backupuser@192.168.0.235" }, "is not a valid login"},
		{"login with a space", func(s *Source) { s.Login = "dam ask" }, "is not a valid login"},
		{"login with a tab", func(s *Source) { s.Login = "dam\task" }, "is not a valid login"},
		{"login with shell syntax", func(s *Source) { s.Login = "dam;ask" }, "is not a valid login"},
		{"login with a path", func(s *Source) { s.Login = "dam/ask" }, "is not a valid login"},
		{"login with a colon", func(s *Source) { s.Login = "dam:ask" }, "is not a valid login"},
		{"login with an equals sign", func(s *Source) { s.Login = "dam=ask" }, "is not a valid login"},
		{"login with a quote", func(s *Source) { s.Login = `dam"ask` }, "is not a valid login"},
		{"login with a backslash", func(s *Source) { s.Login = `dam\ask` }, "is not a valid login"},
		{"login with a dollar", func(s *Source) { s.Login = "host$" }, "is not a valid login"},
		{"login not in ASCII", func(s *Source) { s.Login = "дамаск" }, "is not a valid login"},
		{"login too long", func(s *Source) { s.Login = strings.Repeat("d", 33) }, "is not a valid login"},
		{"no password", func(s *Source) { s.Password = "" }, "the password is empty"},
		{"password with a newline", func(s *Source) { s.Password = "line1\nline2" }, "contains a control character"},
		{"password with a carriage return", func(s *Source) { s.Password = "line\r" }, "contains a control character"},
		{"password with a tab", func(s *Source) { s.Password = "a\tb" }, "contains a control character"},
		{"password with DEL", func(s *Source) { s.Password = "a\x7fb" }, "contains a control character"},
		{"password with NUL", func(s *Source) { s.Password = "a\x00b" }, "contains a control character"},
		{"password with an escape", func(s *Source) { s.Password = "\x1b[31mred" }, "contains a control character"},
		{"password too long", func(s *Source) { s.Password = strings.Repeat("p", MaxPasswordLen+1) }, "longer than 1024 bytes"},
	}
	for _, test := range bad {
		t.Run(test.name, func(t *testing.T) {
			f := newFakeSystem()
			src := testSource()
			test.change(&src)
			_, err := checkWith(context.Background(), src, consentFor("192.168.0.234", allKeys...), testOptions(t), f)
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("error = %v; want it to say %q", err, test.want)
			}
			if len(f.calls) != 0 {
				t.Errorf("a utility ran: %v", f.calls)
			}
			if src.Password != "" && strings.Contains(err.Error(), src.Password) {
				t.Errorf("the error quotes the password")
			}
		})
	}
}

func TestSourceAccepted(t *testing.T) {
	for _, test := range []struct {
		host     string
		port     int
		wantHost string
		wantPort int
	}{
		{"192.168.0.234", 0, "192.168.0.234", DefaultPort},
		{"192.168.0.234", 22, "192.168.0.234", 22},
		{"192.168.0.234", 1, "192.168.0.234", 1},
		{"192.168.0.234", 65535, "192.168.0.234", 65535},
	} {
		src := Source{Host: test.host, Port: test.port, Login: "backupuser", Password: secret}
		host, port, err := normalize(src)
		if err != nil || host != test.wantHost || port != test.wantPort {
			t.Errorf("normalize(%s:%d) = %q, %d, %v; want %q, %d", test.host, test.port, host, port, err, test.wantHost, test.wantPort)
		}
	}
	for _, login := range []string{"a", "_svc", "backupuser", "User.Name-1", strings.Repeat("d", 32)} {
		if !isLogin(login) {
			t.Errorf("login %q is refused", login)
		}
	}
	for _, password := range []string{"with space", "пароль", strings.Repeat("p", MaxPasswordLen), "p@$$w0rd!\"'`~#$%^&*()[]{};<>,.?/|\\_+=-"} {
		if err := checkPassword(password); err != nil {
			t.Errorf("password %q is refused: %v", password, err)
		}
	}
	src := Source{Host: "192.168.0.234", Port: 2222, Login: "backupuser", Password: secret}
	if name := src.String(); name != "backupuser@[192.168.0.234]:2222" {
		t.Errorf("String = %q", name)
	}
	if text := fmt.Sprintf("%v %+v %#v %s", src, src, src, src); strings.Contains(text, secret) {
		t.Errorf("formatting the source shows the password: %q", text)
	}
}

func TestCheckContext(t *testing.T) {
	f := newFakeSystem()
	opt := testOptions(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := checkWith(ctx, testSource(), nil, opt, f); !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled before the start: error = %v", err)
	}
	if _, err := checkWith(nil, testSource(), nil, opt, f); err == nil || err.Error() != "sshsource: nil context" {
		t.Errorf("nil context: error = %v", err)
	}
	if len(f.calls) != 0 {
		t.Errorf("a utility ran: %v", f.calls)
	}
	// A utility that ends with the context reports it as such.
	f = newFakeSystem()
	f.scanErr = context.DeadlineExceeded
	if _, err := checkWith(context.Background(), testSource(), nil, opt, f); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("scan ended with the context: error = %v", err)
	}
	f = newFakeSystem()
	record(t, opt.KnownHosts, allRecorded)
	f.connectErr = context.DeadlineExceeded
	if _, err := checkWith(context.Background(), testSource(), nil, opt, f); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("connect ended with the context: error = %v", err)
	}
}

func TestReasonRedactsAndBounds(t *testing.T) {
	f := newFakeSystem()
	opt := testOptions(t)
	record(t, opt.KnownHosts, allRecorded)
	f.connectOut = utilityOutput{Status: sshFailure,
		Stderr: "ssh: " + secret + "\r\n" + secret + " \x1b[31mcolored\x1b[0m\n" + strings.Repeat("x", 500) + "\n"}
	result, err := checkWith(context.Background(), testSource(), nil, opt, f)
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != Failed || !strings.HasPrefix(result.Reason, "connection failed: ssh: *** *** ") {
		t.Errorf("reason = %q", result.Reason)
	}
	if strings.Contains(result.Reason, secret) || strings.Contains(result.Reason, "\x1b") || strings.ContainsAny(result.Reason, "\r\n\t") {
		t.Errorf("the reason carries the password, an escape or a line break: %q", result.Reason)
	}
	if runes := []rune(result.Reason); len(runes) > len("connection failed: ")+reasonDetailLen+len("...") {
		t.Errorf("the reason is %d runes long", len(runes))
	}
	if !strings.HasSuffix(result.Reason, "...") {
		t.Errorf("a cut reason says so: %q", result.Reason)
	}
}

func TestDefaultKnownHosts(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home) // what os.UserHomeDir reads on Windows
	if DefaultOptions().KnownHosts != filepath.Join(home, ".ssh", "known_hosts") {
		t.Fatalf("DefaultOptions names %q", DefaultOptions().KnownHosts)
	}
	opt := Options{} // no path: the regular ~/.ssh/known_hosts of the service user
	f := newFakeSystem()
	src := testSource()
	result, err := checkWith(context.Background(), src, nil, opt, f)
	if err != nil || result.Status != UnknownKey {
		t.Fatalf("first check = %q, %v; want %q", result.Status, err, UnknownKey)
	}
	result, err = checkWith(context.Background(), src, consentFor(result.Address, result.Keys...), opt, f)
	if err != nil || result.Status != OK {
		t.Fatalf("second check = %q, %v; want %q", result.Status, err, OK)
	}
	if got, _ := os.ReadFile(filepath.Join(home, ".ssh", "known_hosts")); string(got) != allConsented {
		t.Errorf("known_hosts = %q", got)
	}
	if f.request.KnownHosts != filepath.Join(home, ".ssh", "known_hosts") {
		t.Errorf("ssh was given %q", f.request.KnownHosts)
	}
}

func TestCheckOnThisHost(t *testing.T) {
	if runtime.GOOS == "linux" {
		t.Skip("the Linux layer is exercised with stub utilities in system_linux_test.go")
	}
	if _, err := Check(context.Background(), testSource(), nil); !errors.Is(err, ErrUnsupported) {
		t.Errorf("Check = %v; want ErrUnsupported", err)
	}
}

func TestSshpassArgs(t *testing.T) {
	req := connectRequest{Host: "192.168.0.234", Port: 2222, Login: "backupuser", Password: secret,
		KnownHosts: "/root/.ssh/known_hosts", Timeout: 7 * time.Second}
	want := []string{"-d", "3", "/usr/bin/ssh", "-F", "/dev/null",
		"-o", "UserKnownHostsFile=/root/.ssh/known_hosts",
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
		"-o", "ConnectTimeout=7",
		"-l", "backupuser", "-p", "2222", "192.168.0.234", "true"}
	got := sshpassArgs("/usr/bin/ssh", req)
	if !slices.Equal(got, want) {
		t.Errorf("arguments:\n got %q\nwant %q", got, want)
	}
	// The password is in no argument; the login and the server are one
	// argument each; the remote command is the fixed true, alone and last.
	for _, arg := range got {
		if strings.Contains(arg, secret) {
			t.Errorf("an argument carries the password: %q", arg)
		}
	}
	if n := len(got); n < 2 || got[n-1] != "true" || got[n-2] != "192.168.0.234" {
		t.Errorf("the command does not end with the server and true: %q", got)
	}
	if count := strings.Count(strings.Join(got, "\x00"), "\x00true"); count != 1 {
		t.Errorf("true appears %d times", count)
	}
}

func TestSeconds(t *testing.T) {
	for _, test := range []struct {
		duration time.Duration
		want     string
	}{
		{0, "1"}, {500 * time.Millisecond, "1"}, {time.Second, "1"}, {9*time.Second + 900*time.Millisecond, "9"},
		{10 * time.Second, "10"}, {90 * time.Second, "90"},
	} {
		if got := seconds(test.duration); got != test.want {
			t.Errorf("seconds(%s) = %q; want %q", test.duration, got, test.want)
		}
	}
}
