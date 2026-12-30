package sshsource

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// Public halves of throwaway keys generated for these tests (their private
// halves were deleted), with the fingerprints ssh-keygen -l printed for
// them, and the hashed entries ssh-keygen -H wrote for them.
const (
	keyA = "AAAAC3NzaC1lZDI1NTE5AAAAIIGiItrzyWqWERPLiAcemWy+yaAZU6kaXxpiinY7X2bC" // ssh-ed25519
	fpA  = "SHA256:Upco1w7GGdHH/hpblo+reLototf5VvkMiqA912leWl8"
	keyB = "AAAAC3NzaC1lZDI1NTE5AAAAIGB5C/oG4Cal69NHOWH71CZmpjYDS2FjkBn80EaEIfjE" // ssh-ed25519, another one
	fpB  = "SHA256:sUBITvsrNaKXRPhM8xaWlurx1g3b0a7sOU85wsFfkn4"
	keyC = "AAAAE2VjZHNhLXNoYTItbmlzdHAyNTYAAAAIbmlzdHAyNTYAAABBBBSxcuk566HacRZrzul53HLQ/0uCDZypvYkAouA4mMwvnKdznPXvL+u6f7ng+xcqCzEwA+XPLjo1AzJ3oYtLA6M=" // ecdsa-sha2-nistp256
	fpC  = "SHA256:nfYIffSGSsMQba43CLYkCBM6w7mqM6sOkPW6aHlwR8g"
	keyD = "AAAAB3NzaC1yc2EAAAADAQABAAABAQD33B/iHiUCZx832fOqWnAlvcY0rUrF8IarUveVVOTUQW9txKjMlreAcvVjtk1agUOt2ae6O1oMlAgwL4wdOZuD/7Tccn1+U1ZuK7ahC5e5m6YEswV0FQ6+7hPnUfE9oiBPdVlZUzRY/NtsLKcUQqm8Jp5qYPYgkmUSbedykpl8M52rfCXKAMBjtiC/Hhan4x0XizkMBrKcCLVD4hHlgvWP6ztWt0rILONS37N1Fgr2ZPYezQICCKj3EDIqFQx4yf6a1alBSclXZ+0EuL1RyqoyiRxsPU972zErFJ3W8lIdGpk/fBs5K2wIghJEIa2ixVWGaS1eZVfLYBsopqJPed6F" // ssh-rsa
	fpD  = "SHA256:eVrNUtfRbK+9kb3N3c1qY+jTCAvvAvnkHcbiGhgqUeE"

	hashedHost  = "|1|akO3KreAAXIWybR29Nt4+E3VJJs=|M+PoSvnFoJZXqIsWy6Jv3MlYFjk=" // of 192.168.0.234
	hashedPort  = "|1|UYIExPw8Mgkf0LjbzrahGT1KztQ=|fO2T8t5Xb08fZQ4wY8pA3/8oKmw=" // of [192.168.0.234]:2222
	hashedOther = "|1|7Dkk4iQZbCpATVr3WqP244MtK9M=|tjuDi5yYLGdGT+xPCiFR3VUN308=" // of 192.168.0.235
)

const (
	lineA      = "ssh-ed25519 " + keyA
	lineB      = "ssh-ed25519 " + keyB
	lineC      = "ecdsa-sha2-nistp256 " + keyC
	lineD      = "ssh-rsa " + keyD
	scanOutput = "# 192.168.0.234:22 SSH-2.0-OpenSSH_9.9p1 Debian-3+deb13u2\n" +
		"192.168.0.234 " + lineD + "\n" +
		"192.168.0.234 " + lineA + "\n" +
		"192.168.0.234 " + lineC + " comment from the server\n"
)

func TestFingerprint(t *testing.T) {
	for _, test := range []struct{ typ, text, want string }{
		{"ssh-ed25519", keyA, fpA},
		{"ssh-ed25519", keyB, fpB},
		{"ecdsa-sha2-nistp256", keyC, fpC},
		{"ssh-rsa", keyD, fpD},
	} {
		key, err := parseHostKey(test.typ, test.text)
		if err != nil {
			t.Fatalf("parseHostKey(%s): %v", test.typ, err)
		}
		if got := key.fingerprint(); got != (Key{Type: test.typ, SHA256: test.want}) {
			t.Errorf("fingerprint(%s) = %v; want %s %s", test.typ, got, test.typ, test.want)
		}
	}
}

func TestParseKeyScan(t *testing.T) {
	keys, err := parseKeyScan([]byte(scanOutput))
	if err != nil {
		t.Fatalf("parseKeyScan: %v", err)
	}
	var got []Key
	for _, key := range keys {
		got = append(got, key.fingerprint())
	}
	want := []Key{{"ecdsa-sha2-nistp256", fpC}, {"ssh-ed25519", fpA}, {"ssh-rsa", fpD}}
	if len(got) != len(want) {
		t.Fatalf("keys = %v; want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("keys[%d] = %v; want %v", i, got[i], want[i])
		}
	}
	// The round trip: what is written is what was read.
	if line := keys[1].line("192.168.0.234"); line != "192.168.0.234 "+lineA+"\n" {
		t.Errorf("line = %q", line)
	}

	// Another port: the host field is the bracketed form.
	keys, err = parseKeyScan([]byte("[192.168.0.234]:2222 " + lineB + "\n\n[192.168.0.234]:2222 " + lineB + "\n"))
	if err != nil || len(keys) != 1 || keys[0].fingerprint().SHA256 != fpB {
		t.Errorf("parseKeyScan(bracketed, twice) = %v, %v; want one %s", keys, err, fpB)
	}
	// Nothing, or only comments, is no key and no error.
	for _, raw := range []string{"", "\n\n", "# 192.168.0.234:22 SSH-2.0-OpenSSH_9.9\n   \n"} {
		if keys, err := parseKeyScan([]byte(raw)); err != nil || len(keys) != 0 {
			t.Errorf("parseKeyScan(%q) = %v, %v; want nothing", raw, keys, err)
		}
	}
	// Two keys of one type are both kept.
	keys, err = parseKeyScan([]byte("192.168.0.234 " + lineA + "\n192.168.0.234 " + lineB + "\n"))
	if err != nil || len(keys) != 2 {
		t.Errorf("two keys of one type: %v, %v", keys, err)
	}
}

// manyKeys is one more line than a scan may present, each with its own key.
func manyKeys() string {
	var text strings.Builder
	for i := 0; i <= maxScanKeys; i++ {
		blob := make([]byte, 4+len("ssh-ed25519")+32)
		binary.BigEndian.PutUint32(blob, uint32(len("ssh-ed25519")))
		copy(blob[4:], "ssh-ed25519")
		blob[len(blob)-1] = byte(i)
		text.WriteString("192.168.0.234 ssh-ed25519 " + base64.StdEncoding.EncodeToString(blob) + "\n")
	}
	return text.String()
}

func TestParseKeyScanRefuses(t *testing.T) {
	for _, test := range []struct{ raw, want string }{
		{"192.168.0.234 host\n", "without a host, a type and a key"},
		{"192.168.0.234 just some text\n", "unsupported host key type"},
		{"192.168.0.234 ssh-foo " + keyA + "\n", "unsupported host key type"},
		{"192.168.0.234 ssh-ed25519 not*base64\n", "is not a key"},
		{"192.168.0.234 ssh-ed25519 AAAA\n", "is not a key"},
		{"192.168.0.234 ssh-rsa " + keyA + "\n", "does not carry its type"},
		{"192.168.0.234 ssh-ed25519 " + keyA + strings.Repeat("A", maxKeyText) + "\n", "longer than a key"},
		{manyKeys(), "more than"},
	} {
		_, err := parseKeyScan([]byte(test.raw))
		if err == nil || !strings.Contains(err.Error(), test.want) {
			t.Errorf("parseKeyScan(%q...) error = %v; want it to say %q", test.raw[:min(40, len(test.raw))], err, test.want)
		}
	}
}

func TestClassify(t *testing.T) {
	a, _ := parseHostKey("ssh-ed25519", keyA)
	b, _ := parseHostKey("ssh-ed25519", keyB)
	record := func(entries ...knownKey) []knownKey { return entries }
	tests := []struct {
		name    string
		entries []knownKey
		want    keyState
		plain   int
	}{
		{"nothing recorded", nil, keyUnknown, 0},
		{"another type recorded", record(knownKey{Type: "ssh-rsa", Blob: []byte("x")}), keyUnknown, 0},
		{"the same key", record(knownKey{Type: a.Type, Blob: a.Blob}), keyKnown, 0},
		{"another key of the type", record(knownKey{Type: b.Type, Blob: b.Blob}), keyChanged, 1},
		{"revoked", record(knownKey{Type: a.Type, Blob: a.Blob, Revoked: true}), keyRevoked, 0},
		{"revoked wins over the plain record", record(knownKey{Type: a.Type, Blob: a.Blob}, knownKey{Type: a.Type, Blob: a.Blob, Revoked: true}), keyRevoked, 0},
		{"the same key next to another", record(knownKey{Type: b.Type, Blob: b.Blob}, knownKey{Type: a.Type, Blob: a.Blob}), keyKnown, 0},
		{"changed with several recorded", record(knownKey{Type: b.Type, Blob: b.Blob}, knownKey{Type: b.Type, Blob: []byte("y")}), keyChanged, 2},
	}
	for _, test := range tests {
		state, plain := classify(a, test.entries)
		if state != test.want || len(plain) != test.plain {
			t.Errorf("%s: classify = %v, %d plain; want %v, %d plain", test.name, state, len(plain), test.want, test.plain)
		}
	}
}

func TestHashedName(t *testing.T) {
	for _, test := range []struct {
		pattern, address string
		want             bool
	}{
		{hashedHost, "192.168.0.234", true},
		{hashedHost, "192.168.0.235", false},
		{hashedHost, "[192.168.0.234]:2222", false},
		{hashedPort, "[192.168.0.234]:2222", true},
		{hashedPort, "192.168.0.234", false},
		{hashedOther, "192.168.0.235", true},
		{hashedOther, "192.168.0.234", false},
		{"|1|not base64!|M+PoSvnFoJZXqIsWy6Jv3MlYFjk=", "192.168.0.234", false},
		{"|1|akO3KreAAXIWybR29Nt4+E3VJJs=", "192.168.0.234", false},
		{"|2|akO3KreAAXIWybR29Nt4+E3VJJs=|M+PoSvnFoJZXqIsWy6Jv3MlYFjk=", "192.168.0.234", false},
	} {
		if got := hashedName(test.pattern, test.address); got != test.want {
			t.Errorf("hashedName(%q, %q) = %v; want %v", test.pattern, test.address, got, test.want)
		}
	}
}

func TestParseKnownHosts(t *testing.T) {
	text := strings.Join([]string{
		"# a comment",
		"",
		"192.168.0.234 " + lineA,
		"[192.168.0.234]:2222 " + lineB,
		"debian.lan,192.168.0.234 " + lineC + " a comment",
		"192.168.0.235 " + lineD,
		hashedHost + " " + lineB,
		hashedPort + " " + lineA,
		hashedOther + " " + lineC,
		"@revoked 192.168.0.234 " + lineD,
		"@revoked [192.168.0.234]:2222 " + lineC,
		"@cert-authority 192.168.0.234 " + lineD,
		"192.168.0.234 ssh-ed25519 !!!",
		"192.168.0.234 broken",
		"192.168.0.234* " + lineD,
		"!192.168.0.234 " + lineD,
	}, "\n") + "\n"
	tests := []struct {
		address string
		want    []string
	}{
		{"192.168.0.234", []string{"ssh-ed25519 " + keyA, "ecdsa-sha2-nistp256 " + keyC, "ssh-ed25519 " + keyB, "revoked ssh-rsa " + keyD}},
		{"[192.168.0.234]:2222", []string{"ssh-ed25519 " + keyB, "ssh-ed25519 " + keyA, "revoked ecdsa-sha2-nistp256 " + keyC}},
		{"192.168.0.236", nil},
	}
	for _, test := range tests {
		keys := parseKnownHosts(text, test.address)
		var got []string
		for _, key := range keys {
			name := key.Type + " " + base64.StdEncoding.EncodeToString(key.Blob)
			if key.Revoked {
				name = "revoked " + name
			}
			got = append(got, name)
		}
		if strings.Join(got, "|") != strings.Join(test.want, "|") {
			t.Errorf("parseKnownHosts(%s) =\n%v\nwant\n%v", test.address, got, test.want)
		}
	}
}

func TestReadKnownHosts(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "known_hosts")
	// A missing file records nothing.
	keys, err := readKnownHosts(path, "192.168.0.234")
	if err != nil || len(keys) != 0 {
		t.Fatalf("readKnownHosts(missing) = %v, %v; want nothing", keys, err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("readKnownHosts created the file: %v", err)
	}
	if err := os.WriteFile(path, []byte("192.168.0.234 "+lineA+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	keys, err = readKnownHosts(path, "192.168.0.234")
	if err != nil || len(keys) != 1 || keys[0].Type != "ssh-ed25519" || !bytes.Equal(keys[0].Blob, a.Blob) {
		t.Errorf("readKnownHosts = %v, %v; want the one key", keys, err)
	}
	// What cannot be read decides nothing.
	if _, err := readKnownHosts(dir, "192.168.0.234"); err == nil {
		t.Errorf("readKnownHosts(directory) returned no error")
	}
}

var (
	a, _ = parseHostKey("ssh-ed25519", keyA)
	b, _ = parseHostKey("ssh-ed25519", keyB)
	c, _ = parseHostKey("ecdsa-sha2-nistp256", keyC)
	d, _ = parseHostKey("ssh-rsa", keyD)
)

func TestAppendKnownHosts(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, ".ssh", "known_hosts")
	// The directory and the file are created; the record is one line per key.
	if err := appendKnownHosts(path, "192.168.0.234", []hostKey{c, d}); err != nil {
		t.Fatalf("appendKnownHosts: %v", err)
	}
	want := "192.168.0.234 " + lineC + "\n192.168.0.234 " + lineD + "\n"
	if got, _ := os.ReadFile(path); string(got) != want {
		t.Fatalf("known_hosts = %q; want %q", got, want)
	}
	if runtime.GOOS != "windows" {
		if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o600 {
			t.Errorf("mode of known_hosts = %v, %v; want 0600", info.Mode().Perm(), err)
		}
		if info, err := os.Stat(filepath.Dir(path)); err != nil || info.Mode().Perm() != 0o700 {
			t.Errorf("mode of .ssh = %v, %v; want 0700", info.Mode().Perm(), err)
		}
	}
	// What is recorded stays; another port is another name.
	if err := appendKnownHosts(path, "[192.168.0.234]:2222", []hostKey{a}); err != nil {
		t.Fatalf("appendKnownHosts again: %v", err)
	}
	want += "[192.168.0.234]:2222 " + lineA + "\n"
	if got, _ := os.ReadFile(path); string(got) != want {
		t.Errorf("known_hosts = %q; want %q", got, want)
	}
	// A file without a newline at its end keeps its last line intact.
	odd := filepath.Join(dir, "odd")
	if err := os.WriteFile(odd, []byte("192.168.0.234 "+lineA), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := appendKnownHosts(odd, "192.168.0.234", []hostKey{b}); err != nil {
		t.Fatalf("appendKnownHosts(odd): %v", err)
	}
	if got, _ := os.ReadFile(odd); string(got) != "192.168.0.234 "+lineA+"\n192.168.0.234 "+lineB+"\n" {
		t.Errorf("odd = %q", got)
	}
	// A directory in place of the file is an error.
	if err := appendKnownHosts(dir, "192.168.0.234", []hostKey{a}); err == nil {
		t.Errorf("appendKnownHosts(directory) returned no error")
	}
}
