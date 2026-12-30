package sshsource

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

const (
	maxScanKeys = 64        // keys one scan may present
	maxKeyText  = 64 * 1024 // bytes of one line, and of one decoded key
)

// hostKeyTypes are the host key types OpenSSH negotiates. A key of another
// type is refused: it could not be told from a malformed line.
var hostKeyTypes = map[string]bool{
	"ssh-ed25519":                        true,
	"ssh-rsa":                            true,
	"ssh-dss":                            true,
	"ecdsa-sha2-nistp256":                true,
	"ecdsa-sha2-nistp384":                true,
	"ecdsa-sha2-nistp521":                true,
	"sk-ssh-ed25519@openssh.com":         true,
	"sk-ecdsa-sha2-nistp256@openssh.com": true,
}

// hostKey is a server key as ssh-keyscan read it: its type and the decoded
// key blob, the bytes the SHA256 fingerprint is taken of.
type hostKey struct {
	Type string
	Blob []byte
}

// fingerprint is the key the way ssh-keygen -l shows it: SHA256 over the
// blob, base64 without padding.
func (k hostKey) fingerprint() Key {
	sum := sha256.Sum256(k.Blob)
	return Key{Type: k.Type, SHA256: "SHA256:" + base64.RawStdEncoding.EncodeToString(sum[:])}
}

// line is the known_hosts record of the key for address.
func (k hostKey) line(address string) string {
	return address + " " + k.Type + " " + base64.StdEncoding.EncodeToString(k.Blob) + "\n"
}

// keyState is how a scanned key stands against the record of known_hosts.
type keyState int

const (
	keyKnown   keyState = iota // recorded, and the same key
	keyUnknown                 // nothing of its type is recorded
	keyChanged                 // another key of its type is recorded
	keyRevoked                 // the key is recorded as revoked
)

// knownKey is one key recorded in known_hosts for the address.
type knownKey struct {
	Type    string
	Blob    []byte
	Revoked bool
}

// classify compares a scanned key with the record for its type. plain is
// every plain record of the type, for the report of a change.
func classify(key hostKey, entries []knownKey) (state keyState, plain []knownKey) {
	for _, entry := range entries {
		if entry.Type == key.Type && entry.Revoked && bytes.Equal(entry.Blob, key.Blob) {
			return keyRevoked, nil
		}
	}
	for _, entry := range entries {
		if entry.Type != key.Type || entry.Revoked {
			continue
		}
		if bytes.Equal(entry.Blob, key.Blob) {
			return keyKnown, nil
		}
		plain = append(plain, entry)
	}
	if len(plain) > 0 {
		return keyChanged, plain
	}
	return keyUnknown, nil
}

// parseKeyScan reads the standard output of ssh-keyscan for one server:
// comment lines, and one "host type key" line per key. Anything else is an
// error: the keys decide what is trusted, so they are read strictly.
func parseKeyScan(raw []byte) ([]hostKey, error) {
	var keys []hostKey
	seen := make(map[string]bool)
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if len(keys) == maxScanKeys {
			return nil, fmt.Errorf("returned more than %d keys", maxScanKeys)
		}
		if len(line) > maxKeyText {
			return nil, errors.New("returned a line longer than a key")
		}
		fields := strings.Fields(line)
		if len(fields) < 3 {
			return nil, errors.New("returned a line without a host, a type and a key")
		}
		key, err := parseHostKey(fields[1], fields[2])
		if err != nil {
			return nil, err
		}
		identity := key.Type + " " + base64.StdEncoding.EncodeToString(key.Blob)
		if seen[identity] {
			continue
		}
		seen[identity] = true
		keys = append(keys, key)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].Type != keys[j].Type {
			return keys[i].Type < keys[j].Type
		}
		return keys[i].fingerprint().SHA256 < keys[j].fingerprint().SHA256
	})
	return keys, nil
}

// parseHostKey decodes the base64 text of a key and checks that the blob
// carries its own type, as every SSH public key blob does.
func parseHostKey(typ, text string) (hostKey, error) {
	if !hostKeyTypes[typ] {
		return hostKey{}, fmt.Errorf("returned the unsupported host key type %q", typ)
	}
	if len(text) > maxKeyText {
		return hostKey{}, fmt.Errorf("returned a %s key longer than a key", typ)
	}
	blob, err := base64.StdEncoding.DecodeString(text)
	if err != nil || len(blob) < 4 || len(blob) > maxKeyText {
		return hostKey{}, fmt.Errorf("returned a %s key that is not a key", typ)
	}
	if name := int(binary.BigEndian.Uint32(blob[:4])); name != len(typ) || 4+name > len(blob) || string(blob[4:4+name]) != typ {
		return hostKey{}, fmt.Errorf("returned a %s key that does not carry its type", typ)
	}
	return hostKey{Type: typ, Blob: blob}, nil
}

// readKnownHosts returns every key recorded for address in known_hosts:
// plain records and revoked ones. A missing file records nothing.
func readKnownHosts(path, address string) ([]knownKey, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return parseKnownHosts(string(data), address), nil
}

// parseKnownHosts keeps the lines that name address. Patterns and negations
// are not interpreted: only the address itself, plainly or hashed, names the
// server, so a wider pattern is at most an extra confirmation, never a
// silent trust. A line that does not parse decides nothing, as it does not
// for ssh. Certificate authorities are not records of a key.
func parseKnownHosts(text, address string) []knownKey {
	var keys []knownKey
	for _, line := range strings.Split(text, "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 || strings.HasPrefix(fields[0], "#") {
			continue
		}
		revoked := false
		if strings.HasPrefix(fields[0], "@") {
			if fields[0] != "@revoked" {
				continue
			}
			revoked = true
			fields = fields[1:]
		}
		if len(fields) < 3 || !namesAddress(fields[0], address) {
			continue
		}
		blob, err := base64.StdEncoding.DecodeString(fields[2])
		if err != nil {
			continue
		}
		keys = append(keys, knownKey{Type: fields[1], Blob: blob, Revoked: revoked})
	}
	return keys
}

// namesAddress reports whether the host patterns of a line name address.
func namesAddress(patterns, address string) bool {
	for _, pattern := range strings.Split(patterns, ",") {
		if pattern == address || hashedName(pattern, address) {
			return true
		}
	}
	return false
}

// hashedName matches a "|1|salt|hash" pattern: the HMAC-SHA1 of the name,
// keyed by the salt. This is the form ssh-keygen -H writes; the hash hides
// the name, the trust is in the file.
func hashedName(pattern, address string) bool {
	parts := strings.Split(pattern, "|")
	if len(parts) != 4 || parts[0] != "" || parts[1] != "1" {
		return false
	}
	salt, err := base64.StdEncoding.DecodeString(parts[2])
	if err != nil {
		return false
	}
	hash, err := base64.StdEncoding.DecodeString(parts[3])
	if err != nil {
		return false
	}
	mac := hmac.New(sha1.New, salt)
	mac.Write([]byte(address))
	return hmac.Equal(mac.Sum(nil), hash)
}

// appendKnownHosts writes the keys to known_hosts as the records of
// address, one line each and in one write. The file is created with 0600
// and its directory with 0700 when missing; nothing already in it changes.
func appendKnownHosts(path, address string, keys []hostKey) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	// Readable and appending: the last byte is looked at through the same
	// descriptor, and every write lands at the end.
	file, err := os.OpenFile(path, os.O_RDWR|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		return err
	}
	defer file.Close()
	// A file that does not end with a newline gets one first, so that its
	// last line stays intact; a last byte that cannot be read ends the write.
	last, err := lastByte(file)
	if err != nil {
		return err
	}
	var text strings.Builder
	if last != '\n' {
		text.WriteByte('\n')
	}
	for _, key := range keys {
		text.WriteString(key.line(address))
	}
	if _, err := file.WriteString(text.String()); err != nil {
		return err
	}
	return file.Sync()
}

// lastByte is the last byte of an open file; an empty file counts as ending
// with a newline.
func lastByte(file *os.File) (byte, error) {
	info, err := file.Stat()
	if err != nil {
		return 0, err
	}
	if info.Size() == 0 {
		return '\n', nil
	}
	var last [1]byte
	if _, err := file.ReadAt(last[:], info.Size()-1); err != nil {
		return 0, err
	}
	return last[0], nil
}
