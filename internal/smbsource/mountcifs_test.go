package smbsource

import (
	"reflect"
	"strings"
	"testing"
)

// TestMountCIFSArgs is the command of mount.cifs: the service, the mount
// point, no update of the mount tables of user space, and the options with
// everything that was asked for. The login and the password are not among
// the arguments, and the credentials file is not inside the mount point.
func TestMountCIFSArgs(t *testing.T) {
	src := Source{Host: "192.168.0.234", Login: "backupuser", Password: secret, Share: "Моя шара $ с пробелом"}
	_, unc, err := normalize(src)
	if err != nil {
		t.Fatal(err)
	}
	cred := "/run/backup-panel/smb/op-0123456789abcdef0123456789abcdef/cred"
	point := "/run/backup-panel/smb/op-0123456789abcdef0123456789abcdef/mnt"
	args := mountCIFSArgs(unc, point, cred)
	want := []string{unc, point, "-n", "-o", "port=445,vers=3,ro,nosuid,nodev,noexec,nosharesock,credentials=" + cred}
	if !reflect.DeepEqual(args, want) {
		t.Errorf("args = %q;\nwant %q", args, want)
	}
	for _, arg := range args {
		if strings.Contains(arg, secret) || strings.Contains(arg, "backupuser") {
			t.Errorf("an argument carries the login or the password: %q", arg)
		}
	}
	if len(args) != 5 || args[0] != "//192.168.0.234/Моя шара $ с пробелом" {
		t.Errorf("the service is not one argument: %q", args)
	}
	for _, forbidden := range []string{"domain=", "username=", "password=", "vers=2", "vers=1", "sloppy", "guest", "noexec,exec"} {
		if strings.Contains(args[4], forbidden) {
			t.Errorf("the options carry %q: %q", forbidden, args[4])
		}
	}
	if hasOption(args[4], "rw") || !hasOption(args[4], "ro") || !hasOption(args[4], "nosharesock") || !hasOption(args[4], "port=445") {
		t.Errorf("the options are not the ones that were asked for: %q", args[4])
	}
}

// TestCredentialsFileIsOutsideMountPoint is the layout of one operation:
// the credentials file lies next to the mount point, never inside it.
func TestCredentialsFileIsOutsideMountPoint(t *testing.T) {
	op := "/run/backup-panel/smb/op-0123456789abcdef0123456789abcdef"
	if strings.HasPrefix(op+"/"+credName, op+"/"+mountPointName+"/") {
		t.Error("the credentials file lies inside the mount point")
	}
	if mountPointName == credName {
		t.Error("the mount point and the credentials file have one name")
	}
}

// TestHelperEnvironment is all mount.cifs gets: PATH and the C locale,
// whatever the service's environment holds.
func TestHelperEnvironment(t *testing.T) {
	t.Setenv("USER", "backupuser")
	t.Setenv("PASSWD", secret)
	t.Setenv("PASSWD2", "second")
	t.Setenv("HOME", "/root")
	env := helperEnvironment()
	if len(env) != 2 {
		t.Fatalf("environment = %q; want PATH and LC_ALL alone", env)
	}
	if !strings.HasPrefix(env[0], "PATH=") || env[1] != "LC_ALL=C" {
		t.Errorf("environment = %q", env)
	}
	for _, variable := range env {
		for _, name := range []string{"USER=", "PASSWD=", "PASSWD2=", "HOME="} {
			if strings.HasPrefix(variable, name) || strings.Contains(variable, secret) {
				t.Errorf("the environment carries %q: %q", name, variable)
			}
		}
	}
}

// TestCredentials is the content of the credentials file: the login and
// the password on one line each, no domain, and the password as it is.
func TestCredentials(t *testing.T) {
	src := Source{Host: "192.168.0.234", Login: "Иван Иванов", Password: "pa'ss\"word, with; everything = and@at", Share: "s"}
	want := "username=Иван Иванов\npassword=pa'ss\"word, with; everything = and@at\n"
	if got := string(credentials(src)); got != want {
		t.Errorf("credentials = %q; want %q", got, want)
	}
	for _, line := range strings.Split(strings.TrimSuffix(string(credentials(src)), "\n"), "\n") {
		if strings.HasPrefix(strings.ToLower(line), "domain") {
			t.Errorf("the credentials file names a domain: %q", line)
		}
	}
}

// TestDescribe is every class of how mount.cifs can end, and that the
// password never reaches a reason.
func TestDescribe(t *testing.T) {
	long := strings.Repeat("x", reasonDetailLen*2)
	for _, test := range []struct {
		name    string
		out     utilityOutput
		kind    Kind
		reason  string
		noWords []string
	}{
		{"a signal", utilityOutput{Status: -1}, KindUtility, "terminated by a signal", nil},
		{"not root", utilityOutput{Status: 1, Stderr: "mount.cifs: only root can mount //h/s on /m\n"}, KindHost, "only root", nil},
		{"operation not permitted", utilityOutput{Status: 1, Stderr: "mount error(1): Operation not permitted\n"}, KindHost, "not allowed to mount", nil},
		{"permission denied", utilityOutput{Status: 32, Stderr: "mount error(13): Permission denied\nRefer to the mount.cifs(8) manual page (e.g. man mount.cifs) and kernel log messages (dmesg)\n"},
			KindAuthorization, "the server did not accept the login, the password or the share: mount error(13): Permission denied Refer to", nil},
		{"logon failure", utilityOutput{Status: 13, Stderr: " mount error(13): Logon failure\n"}, KindAuthorization, "did not accept", nil},
		{"bad password", utilityOutput{Status: 1, Stderr: "Permission denied - bad username or password\n"}, KindAuthorization, "did not accept", nil},
		{"no such file", utilityOutput{Status: 2, Stderr: "mount error(2): No such file or directory\n"}, KindNotFound, "no share of that name", nil},
		{"host down", utilityOutput{Status: 112, Stderr: "mount error(112): Host is down\n"}, KindUnreachable, "port 445", nil},
		{"timed out", utilityOutput{Status: 110, Stderr: "mount error(110): Connection timed out\n"}, KindUnreachable, "port 445", nil},
		{"refused", utilityOutput{Status: 111, Stderr: "mount error(111): Connection refused\n"}, KindUnreachable, "port 445", nil},
		{"no route", utilityOutput{Status: 113, Stderr: "mount error(113): No route to host\n"}, KindUnreachable, "port 445", nil},
		{"reset", utilityOutput{Status: 104, Stderr: "mount error(104): Connection reset by peer\n"}, KindUnreachable, "port 445", nil},
		{"no SMB 3", utilityOutput{Status: 38, Stderr: "mount error(38): Function not implemented\n"}, KindVersion, "SMB 3.0 or later", nil},
		{"no cifs", utilityOutput{Status: 19, Stderr: "mount error(19): No such device\n"}, KindHost, "cifs module is missing", nil},
		{"no such device or address is not the module", utilityOutput{Status: 6, Stderr: "mount error(6): No such device or address\n"}, KindUtility, "status 6", []string{"cifs module"}},
		{"unreachable on PBS", utilityOutput{Status: 32, Stderr: "mount error(115): could not connect to 192.168.0.234Unable to find suitable address.\n"}, KindUnreachable, "port 445", nil},
		{"in progress", utilityOutput{Status: 115, Stderr: "mount error(115): Operation now in progress\n"}, KindUnreachable, "port 445", nil},
		{"not connected", utilityOutput{Status: 107, Stderr: "mount error(107): Transport endpoint is not connected\n"}, KindUnreachable, "port 445", nil},
		{"anything else", utilityOutput{Status: 255, Stderr: "mount error(5): Input/output error\n"}, KindUtility, "status 255: mount error(5): Input/output error", nil},
		{"stdout counts", utilityOutput{Status: 1, Stdout: "Unable to find suitable address.\n"}, KindUtility, "status 1: Unable to find suitable address.", nil},
		{"nothing written", utilityOutput{Status: 3}, KindUtility, "status 3", []string{"status 3:"}},
		{"the password echoed", utilityOutput{Status: 13, Stderr: "password=" + secret + "\nmount error(13): Permission denied"}, KindAuthorization, "password=***", []string{secret}},
		{"bounded", utilityOutput{Status: 1, Stderr: long}, KindUtility, long[:reasonDetailLen] + "...", []string{long}},
	} {
		t.Run(test.name, func(t *testing.T) {
			kind, reason := describe(test.out, secret)
			if kind != test.kind {
				t.Errorf("kind = %q; want %q", kind, test.kind)
			}
			if !strings.Contains(reason, test.reason) {
				t.Errorf("reason = %q; want it to say %q", reason, test.reason)
			}
			for _, word := range test.noWords {
				if strings.Contains(reason, word) {
					t.Errorf("reason = %q carries %q", reason, word)
				}
			}
			if len([]rune(reason)) > len([]rune(test.reason))+reasonDetailLen && test.name != "bounded" {
				t.Errorf("reason = %q is longer than a diagnosis", reason)
			}
		})
	}
}

// TestDescribeChecksRootBeforePermission: a mount.cifs of a service user
// that is not root is about the host, not about the account.
func TestDescribeChecksRootBeforePermission(t *testing.T) {
	kind, reason := describe(utilityOutput{Status: 1, Stderr: "mount.cifs: permission denied: only root can do that\n"}, secret)
	if kind != KindHost || !strings.Contains(reason, "root") {
		t.Errorf("kind = %q, reason = %q; want the host and root", kind, reason)
	}
}
