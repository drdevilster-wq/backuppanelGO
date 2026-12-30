package smbsource

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestValidate refuses what cannot be one SMB source. The message says
// what is wrong and never quotes the password.
func TestValidate(t *testing.T) {
	good := testSource()
	bad := []struct {
		name string
		src  Source
		want string
	}{
		{"no host", Source{Login: "u", Password: "pw", Share: "s"}, "not an IPv4 address"},
		{"a name", Source{Host: "server", Login: "u", Password: "pw", Share: "s"}, "not an IPv4 address"},
		{"IPv6", Source{Host: "::1", Login: "u", Password: "pw", Share: "s"}, "not an IPv4 address"},
		{"IPv6 with a zone", Source{Host: "fe80::1%eth0", Login: "u", Password: "pw", Share: "s"}, "not an IPv4 address"},
		{"IPv4 in IPv6 form", Source{Host: "::ffff:192.168.0.234", Login: "u", Password: "pw", Share: "s"}, "not an IPv4 address"},
		{"five octets", Source{Host: "192.168.0.234.5", Login: "u", Password: "pw", Share: "s"}, "not an IPv4 address"},
		{"an octet too large", Source{Host: "192.168.0.256", Login: "u", Password: "pw", Share: "s"}, "not an IPv4 address"},
		{"a leading zero", Source{Host: "0192.168.0.234", Login: "u", Password: "pw", Share: "s"}, "not an IPv4 address"},
		{"a port", Source{Host: "192.168.0.234:445", Login: "u", Password: "pw", Share: "s"}, "not an IPv4 address"},
		{"a host with a path", Source{Host: "192.168.0.234/share", Login: "u", Password: "pw", Share: "s"}, "not an IPv4 address"},
		{"spaces around the host", Source{Host: " 192.168.0.234 ", Login: "u", Password: "pw", Share: "s"}, "not an IPv4 address"},
		{"no login", Source{Host: good.Host, Password: "pw", Share: "s"}, "the login is empty"},
		{"a login with a domain", Source{Host: good.Host, Login: `DOMAIN\backupuser`, Password: "pw", Share: "s"}, "the login carries"},
		{"a login with a domain, slash", Source{Host: good.Host, Login: "DOMAIN/backupuser", Password: "pw", Share: "s"}, "the login carries"},
		{"a login with an at", Source{Host: good.Host, Login: "backupuser@corp", Password: "pw", Share: "s"}, "the login carries"},
		{"a login with a password", Source{Host: good.Host, Login: "backupuser%secret", Password: "pw", Share: "s"}, "the login carries"},
		{"a login with a comma", Source{Host: good.Host, Login: "backupuser,root", Password: "pw", Share: "s"}, "the login carries"},
		{"a login with an option", Source{Host: good.Host, Login: "backupuser,guest", Password: "pw", Share: "s"}, "the login carries"},
		{"a login with a colon", Source{Host: good.Host, Login: "backupuser:pw", Password: "pw", Share: "s"}, "the login carries"},
		{"a login with a semicolon", Source{Host: good.Host, Login: "a;b", Password: "pw", Share: "s"}, "the login carries"},
		{"a login with an equal sign", Source{Host: good.Host, Login: "a=b", Password: "pw", Share: "s"}, "the login carries"},
		{"a login with a newline", Source{Host: good.Host, Login: "backupuser\nroot", Password: "pw", Share: "s"}, "control character"},
		{"a login with NUL", Source{Host: good.Host, Login: "backupuser\x00", Password: "pw", Share: "s"}, "control character"},
		{"a login with a tab", Source{Host: good.Host, Login: "backupuser\tx", Password: "pw", Share: "s"}, "control character"},
		{"a login with DEL", Source{Host: good.Host, Login: "backupuser\x7f", Password: "pw", Share: "s"}, "control character"},
		{"a login with a leading space", Source{Host: good.Host, Login: " backupuser", Password: "pw", Share: "s"}, "starts or ends with a space"},
		{"a login with a trailing space", Source{Host: good.Host, Login: "backupuser ", Password: "pw", Share: "s"}, "starts or ends with a space"},
		{"a login that is not UTF-8", Source{Host: good.Host, Login: "dam\xffask", Password: "pw", Share: "s"}, "not valid UTF-8"},
		{"a login too long", Source{Host: good.Host, Login: strings.Repeat("a", MaxLoginLen+1), Password: "pw", Share: "s"}, "longer than 64 bytes"},
		{"a login of two-byte letters too long", Source{Host: good.Host, Login: strings.Repeat("ы", MaxLoginLen/2+1), Password: "pw", Share: "s"}, "longer than 64 bytes"},
		{"no password", Source{Host: good.Host, Login: "u", Share: "s"}, "the password is empty"},
		{"a password with a newline", Source{Host: good.Host, Login: "u", Password: "line\nbreak", Share: "s"}, "control character"},
		{"a password with a carriage return", Source{Host: good.Host, Login: "u", Password: "line\rbreak", Share: "s"}, "control character"},
		{"a password with NUL", Source{Host: good.Host, Login: "u", Password: "nul\x00byte", Share: "s"}, "control character"},
		{"a password with a tab", Source{Host: good.Host, Login: "u", Password: "a\tb", Share: "s"}, "control character"},
		{"a password with an escape", Source{Host: good.Host, Login: "u", Password: "\x1b[31m", Share: "s"}, "control character"},
		{"a password with a leading space", Source{Host: good.Host, Login: "u", Password: " secret", Share: "s"}, "starts or ends with a space"},
		{"a password with a trailing space", Source{Host: good.Host, Login: "u", Password: "secret ", Share: "s"}, "starts or ends with a space"},
		{"a password too long", Source{Host: good.Host, Login: "u", Password: strings.Repeat("p", MaxPasswordLen+1), Share: "s"}, "longer than 120 bytes"},
		{"a password of two-byte letters too long", Source{Host: good.Host, Login: "u", Password: strings.Repeat("ы", MaxPasswordLen/2+1), Share: "s"}, "longer than 120 bytes"},
		{"no share", Source{Host: good.Host, Login: "u", Password: "pw"}, "the share is empty"},
		{"a share with a path", Source{Host: good.Host, Login: "u", Password: "pw", Share: "share/sub"}, "the share name carries"},
		{"a share with a backslash path", Source{Host: good.Host, Login: "u", Password: "pw", Share: `share\sub`}, "the share name carries"},
		{"a share that is a UNC", Source{Host: good.Host, Login: "u", Password: "pw", Share: `\\192.168.0.234\share`}, "the share name carries"},
		{"a share with an account", Source{Host: good.Host, Login: "u", Password: "pw", Share: "user@share"}, "the share name carries"},
		{"a share with a domain", Source{Host: good.Host, Login: "u", Password: "pw", Share: "DOM;share"}, "the share name carries"},
		{"a share with a password", Source{Host: good.Host, Login: "u", Password: "pw", Share: "user%pw@share"}, "the share name carries"},
		{"a share with a colon", Source{Host: good.Host, Login: "u", Password: "pw", Share: "share:stream"}, "the share name carries"},
		{"a share that is a directory", Source{Host: good.Host, Login: "u", Password: "pw", Share: ".."}, "a directory, not a share"},
		{"a share that is this directory", Source{Host: good.Host, Login: "u", Password: "pw", Share: "."}, "a directory, not a share"},
		{"a share with a newline", Source{Host: good.Host, Login: "u", Password: "pw", Share: "share\n"}, "control character"},
		{"a share with NUL", Source{Host: good.Host, Login: "u", Password: "pw", Share: "s\x00h"}, "control character"},
		{"a share with a leading space", Source{Host: good.Host, Login: "u", Password: "pw", Share: " share"}, "starts or ends with a space"},
		{"a share with a trailing space", Source{Host: good.Host, Login: "u", Password: "pw", Share: "share "}, "starts or ends with a space"},
		{"a share that is not UTF-8", Source{Host: good.Host, Login: "u", Password: "pw", Share: "sha\xffre"}, "not valid UTF-8"},
		{"a share too long", Source{Host: good.Host, Login: "u", Password: "pw", Share: strings.Repeat("s", MaxShareLen+1)}, "longer than 80 characters"},
		{"a share of two-byte letters too long", Source{Host: good.Host, Login: "u", Password: "pw", Share: strings.Repeat("ы", MaxShareLen+1)}, "longer than 80 characters"},
	}
	for _, test := range bad {
		t.Run(test.name, func(t *testing.T) {
			err := Validate(test.src)
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("Validate = %v; want it to say %q", err, test.want)
			}
			if !strings.HasPrefix(err.Error(), "smbsource: ") {
				t.Errorf("error = %q; want the prefix of the package", err)
			}
			if password := test.src.Password; len(password) >= 4 && strings.Contains(err.Error(), password) {
				t.Errorf("error = %q quotes the password", err)
			}
		})
	}
}

// TestValidateTakesDataAsData is what a share, a login and a password may
// carry: spaces inside, letters of any alphabet, $ for a hidden share, and
// every punctuation mark that is not a separator of the mechanisms.
func TestValidateTakesDataAsData(t *testing.T) {
	host := testSource().Host
	for _, src := range []Source{
		testSource(),
		{Host: "192.168.0.1", Login: "u", Password: "pw", Share: "s"},
		{Host: "255.255.255.255", Login: "u", Password: "pw", Share: "s"},
		{Host: host, Login: "ivan.ivanov_01-x", Password: "pw", Share: "Секретный архив 2026$"},
		{Host: host, Login: "Иван Иванов", Password: "пароль с пробелами", Share: "Общая папка"},
		{Host: host, Login: "u", Password: "spaces inside are fine", Share: "a b"},
		{Host: host, Login: "u", Password: secret, Share: "share with spaces$"},
		{Host: host, Login: "u", Password: strings.Repeat("ы", MaxPasswordLen/2), Share: "s"},
		{Host: host, Login: strings.Repeat("ы", MaxLoginLen/2), Password: "pw", Share: "s"},
		{Host: host, Login: "u", Password: "pw", Share: strings.Repeat("ы", MaxShareLen)},
		{Host: host, Login: "u", Password: "pw", Share: "a..b"},
		{Host: host, Login: "u", Password: "pw", Share: "..."},
		{Host: host, Login: "u", Password: "pw", Share: "hidden$"},
		{Host: host, Login: "u", Password: "pw", Share: "home$"},
		{Host: host, Login: "u", Password: "pw", Share: "share with spaces and 'quotes' and \"double\""},
		{Host: host, Login: "u", Password: "pw", Share: "$(id)"},
		{Host: host, Login: "u", Password: "pw", Share: "`id`"},
		{Host: host, Login: "u", Password: "pw", Share: "*?[a-z]"},
		{Host: host, Login: "u", Password: "pw", Share: "#comment-like"},
		{Host: host, Login: "u", Password: "pw", Share: "1С Бухгалтерия"},
		{Host: host, Login: "u", Password: "pw", Share: "Кадровый резерв (копия)"},
		{Host: host, Login: "u", Password: "pw", Share: "share|pipe"},
		{Host: host, Login: "u", Password: "pw", Share: "a=b"},
		{Host: host, Login: "u", Password: "pw", Share: "a,b"},
		{Host: host, Login: "u", Password: "pw", Share: "a&b"},
		{Host: host, Login: "u", Password: "pw", Share: "a!b"},
		{Host: host, Login: "u", Password: "pw", Share: "-option"},
		{Host: host, Login: "u", Password: "pw", Share: "~share"},
		{Host: host, Login: "u", Password: "pw", Share: "..share"},
		{Host: host, Login: "u", Password: "pa'ss\"word,with;everything=and@at", Share: "s"},
		{Host: host, Login: "u", Password: "Passwords, with a comma", Share: "s"},
	} {
		if err := Validate(src); err != nil {
			t.Errorf("Validate(%s) = %v; want it accepted", src.String(), err)
		}
	}
}

// TestNormalize is the canonical form of a source: the address as four
// decimal octets, and the service as the mount table names the mount.
func TestNormalize(t *testing.T) {
	src := Source{Host: "192.168.0.234", Login: "Иван", Password: "pw", Share: "Общая папка$"}
	host, unc, err := normalize(src)
	if err != nil || host != "192.168.0.234" || unc != "//192.168.0.234/Общая папка$" {
		t.Errorf("normalize = %q, %q, %v", host, unc, err)
	}
}

// TestSourceHidesPassword is that formatting a source names the share and
// not the password.
func TestSourceHidesPassword(t *testing.T) {
	src := testSource()
	for _, text := range []string{src.String(), fmt.Sprintf("%v", src), fmt.Sprintf("%+v", src), fmt.Sprintf("%#v", src)} {
		if text != "backupuser@192.168.0.234/reports" {
			t.Errorf("formatted = %q", text)
		}
	}
}

// TestFailureText is the failure as one line, with what stays.
func TestFailureText(t *testing.T) {
	err := &Failure{Kind: KindHost, Reason: "the cleanup did not take everything down", Left: []string{"/a: kept, busy"}}
	if want := "smbsource: the cleanup did not take everything down; left on the host: /a: kept, busy"; err.Error() != want {
		t.Errorf("Error() = %q; want %q", err.Error(), want)
	}
	plain := &Failure{Kind: KindUtility, Reason: "mount.cifs ended with status 32"}
	if plain.Error() != "smbsource: mount.cifs ended with status 32" {
		t.Errorf("Error() = %q", plain.Error())
	}
	wrapped := &Failure{Kind: KindCancelled, Reason: "x", Err: context.Canceled}
	if wrapped.Unwrap() != context.Canceled || !errors.Is(wrapped, context.Canceled) {
		t.Error("Unwrap is not the error underneath")
	}
}

// TestOptionsAndLimits is the defaults and what cannot name a directory.
func TestOptionsAndLimits(t *testing.T) {
	def := DefaultOptions()
	if def.Base != DefaultBase || def.MountCIFS != "mount.cifs" || def.MountInfo == "" {
		t.Errorf("DefaultOptions = %+v", def)
	}
	if (Options{}).mountTimeout() != DefaultMountTimeout || (Options{}).cleanupTimeout() != DefaultCleanupTimeout ||
		def.mountTimeout() != 15*time.Second || def.cleanupTimeout() != 15*time.Second {
		t.Error("the default limits are not 15 seconds each")
	}
	if (Options{MountTimeout: time.Second, CleanupTimeout: time.Second}).mountTimeout() != time.Second {
		t.Error("a given mount timeout is not kept")
	}
	for _, opt := range []Options{
		{},
		{Base: "relative", MountInfo: "m", MountCIFS: "c"},
		{Base: "/run/x/", MountInfo: "m", MountCIFS: "c"},
		{Base: "/run//x", MountInfo: "m", MountCIFS: "c"},
		{Base: "/", MountInfo: "m", MountCIFS: "c"},
		{Base: "/run/a,b", MountInfo: "m", MountCIFS: "c"},
		{Base: "/run/a\n", MountInfo: "m", MountCIFS: "c"},
		{Base: "/run/x", MountInfo: "", MountCIFS: "c"},
		{Base: "/run/x", MountInfo: "a,b", MountCIFS: "c"},
		{Base: "/run/x", MountInfo: "m", MountCIFS: ""},
	} {
		if err := checkOptions(opt); err == nil {
			t.Errorf("checkOptions(%+v) = nil; want a refusal", opt)
		} else if !strings.HasPrefix(err.Error(), "smbsource: ") {
			t.Errorf("error = %q; want the prefix of the package", err)
		}
	}
	if err := checkOptions(Options{Base: filepath.Join(t.TempDir(), "smb"), MountInfo: "/proc/self/mountinfo", MountCIFS: "mount.cifs"}); err != nil {
		t.Errorf("checkOptions = %v; want a base under a temporary directory accepted", err)
	}
}

func TestKindOf(t *testing.T) {
	if kindOf(context.DeadlineExceeded) != KindTimeout {
		t.Error("a deadline is not a timeout")
	}
	if kindOf(context.Canceled) != KindCancelled {
		t.Error("a cancellation is not a cancellation")
	}
}
