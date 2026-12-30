// Package sshsource checks that the panel can connect to one configured SSH
// source on Linux: the system OpenSSH client, with the password of the
// source's login handed to sshpass through a pipe the utility inherits.
//
// The check is deliberate and narrow. The server is an IPv4 address with a
// port, a login and a password; one connection runs the fixed command true;
// nothing is transferred, listed or parsed on the server. CheckDirectory
// makes the same connection with a fixed script in place of true that reads
// one directory path from the standard input and only looks at the
// directory: whether rsync is there, and whether the directory exists, can
// be entered and listed. PreviewDirectory makes it with a script that lists
// that directory alone: its first ten entries with their names and kinds,
// and nothing beyond the tenth. The service user's
// regular ~/.ssh/known_hosts is the only record of trust. The server keys
// are read before the password is sent: a key not recorded there is shown
// with its type and SHA256 fingerprint and written only after the
// confirmation of exactly that address and those keys; a key that differs
// from the recorded one blocks the connection whatever was confirmed, and
// nothing is ever removed from known_hosts. No agent, no configuration file,
// no connection multiplexing and no key for authorization take part: the
// password alone.
package sshsource

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/user"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"
)

const (
	// DefaultPort is the port of a source that names none.
	DefaultPort = 22
	// MaxPasswordLen bounds the password. sshpass writes it through a
	// pseudo-terminal line and ssh reads it into a fixed buffer, so beyond
	// this bound a password is refused rather than delivered in part. The
	// bound also keeps the pipe from ever waiting for a reader.
	MaxPasswordLen = 1024
	// DefaultConnectTimeout bounds the TCP connection of both utilities
	// when Options.ConnectTimeout is zero.
	DefaultConnectTimeout = 10 * time.Second

	reasonDetailLen = 200 // runes of a utility's output that a reason may quote
)

// Source is one configured SSH source.
type Source struct {
	Host     string // IPv4 address
	Port     int    // DefaultPort when 0, otherwise 1..65535
	Login    string // the account on the server
	Password string `json:"-"` // its password: a secret. It reaches sshpass through an inherited pipe only
}

// String names the source without its password, so that formatting a Source
// leaks nothing.
func (s Source) String() string {
	return s.Login + "@" + address(s.Host, portOf(s.Port))
}

// GoString is String for the %#v verb.
func (s Source) GoString() string { return s.String() }

// Key is a host key as the administrator sees it: its type and its SHA256
// fingerprint, the way ssh-keygen -l prints them.
type Key struct {
	Type   string // for example "ssh-ed25519"
	SHA256 string // "SHA256:" and the base64 digest
}

// Status is how a check ended.
type Status string

const (
	OK         Status = "ok"               // connected, and the server authorized the login
	UnknownKey Status = "unknown_host_key" // the server offers keys that known_hosts does not record: they wait for a confirmation
	ChangedKey Status = "host_key_changed" // a key of the server differs from the recorded one: blocked
	Failed     Status = "failed"           // the connection, the authorization or a utility failed
)

// Result reports one check. None of its fields carries the password.
type Result struct {
	Failure       FailureKind
	OK            bool // Status is OK
	Status        Status
	Address       string // the server as known_hosts names it: "192.168.0.234" for port 22, "[192.168.0.234]:2222" otherwise
	Keys          []Key  // UnknownKey: every key that waits for the confirmation; ChangedKey: the keys the server offers now
	Recorded      []Key  // ChangedKey: the keys recorded in known_hosts for the same types
	Reason        string // why the status is not OK
	RemoveCommand string // the command for the administrator, run as the service user: ChangedKey, or a key that failed during the connection
	Empty         bool   // OK: the directory has no entry at all, hidden ones included: there is nothing to back up
}

// Consent is the explicit confirmation of what a Result with UnknownKey
// showed: it is bound to the address the keys were shown for and to every
// one of them by type and fingerprint. A consent for another address, or for
// other keys, confirms nothing.
type Consent struct {
	Address string
	Keys    []Key
}

// Options are the utilities and the limits of a check.
type Options struct {
	SSH            string        // the OpenSSH client, "ssh"
	KeyScan        string        // the utility that reads the server keys, "ssh-keyscan"
	SshPass        string        // the utility that answers the password prompt, "sshpass"
	KnownHosts     string        // the service user's known_hosts; empty for ~/.ssh/known_hosts
	ConnectTimeout time.Duration // of the TCP connection of both utilities; DefaultConnectTimeout when zero
}

// DefaultOptions are the utilities of the host and the service user's
// regular known_hosts. The path stays empty when the home directory is not
// known: Check then reports it.
func DefaultOptions() Options {
	known := ""
	if home, err := homeDir(); err == nil {
		known = filepath.Join(home, ".ssh", "known_hosts")
	}
	return Options{SSH: "ssh", KeyScan: "ssh-keyscan", SshPass: "sshpass", KnownHosts: known}
}

var trustMu sync.Mutex

// Check connects to the source the way a backup would, and stops there: the
// server keys are verified against known_hosts, the password is sent only
// after that, and the fixed command true is run.
//
// A nil error means the check ran and Result says how it ended; Result.OK is
// the success. UnknownKey means nothing was written and no password was
// sent: show Result.Keys and call Check again with the Consent once they are
// confirmed. ChangedKey means blocked: nothing was written and no password
// was sent, whatever the consent said. An error means the check could not
// run or decide: the source is invalid, a utility is missing, known_hosts
// cannot be read or written, or the context ended.
func Check(ctx context.Context, src Source, consent *Consent) (Result, error) {
	if ctx == nil {
		return Result{}, errors.New("sshsource: nil context")
	}
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	if _, _, err := normalize(src); err != nil {
		return Result{}, err
	}
	opt := DefaultOptions()
	sys, err := hostSystem(opt)
	if err != nil {
		return Result{}, fmt.Errorf("sshsource: %w", err)
	}
	return checkWith(ctx, src, consent, opt, sys)
}

// checkWith is one check over the given layer: the rules are the same on
// every system, only the two utilities differ.
func checkWith(ctx context.Context, src Source, consent *Consent, opt Options, sys system) (Result, error) {
	return checkWithCommand(ctx, src, consent, opt, sys, remoteCommand{}, func(result Result, outcome utilityOutput) Result {
		return describe(result, outcome, src.Login, src.Password, removeCommand(result.Address, portOf(src.Port)))
	})
}

// remoteCommand is what the connection runs on the server in place of true.
type remoteCommand struct {
	longRunning bool   // caller supplies the scan deadline; keep short TCP timeouts
	command     string // the remote command as one argument of ssh
	stdin       string // what it reads from the standard input first
	noTTY       bool   // no terminal on the server: the command reads its input
}

// checkWithCommand is the check up to the remote command: the record of
// trust, the keys, the consent and the connection, with describe turning
// how the command ended into the result. The early outcomes, UnknownKey and
// ChangedKey, return before the connection is made.
func checkWithCommand(ctx context.Context, src Source, consent *Consent, opt Options, sys system, remote remoteCommand, describe func(Result, utilityOutput) Result) (Result, error) {
	if ctx == nil {
		return Result{}, errors.New("sshsource: nil context")
	}
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	if err := sys.supported(); err != nil {
		return Result{}, err
	}
	host, port, err := normalize(src)
	if err != nil {
		return Result{}, err
	}
	if opt.KnownHosts == "" {
		home, err := homeDir()
		if err != nil {
			return Result{}, fmt.Errorf("sshsource: %w", err)
		}
		opt.KnownHosts = filepath.Join(home, ".ssh", "known_hosts")
	}
	timeout := opt.ConnectTimeout
	if timeout <= 0 {
		timeout = DefaultConnectTimeout
	}
	operationCtx := ctx
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	result := Result{Address: address(host, port)}

	// The record of trust is read first: an unreadable known_hosts decides
	// nothing.
	recorded, err := readKnownHosts(opt.KnownHosts, result.Address)
	if err != nil {
		return Result{}, fmt.Errorf("sshsource: %s: %w", opt.KnownHosts, err)
	}

	// The keys are read before any password exists for the server.
	scanned, err := sys.scan(ctx, host, port, timeout)
	if err != nil {
		if ctx.Err() != nil {
			return Result{}, ctx.Err()
		}
		return Result{}, fmt.Errorf("sshsource: %w", err)
	}
	offered, err := parseKeyScan(scanned.Stdout)
	if err != nil {
		return Result{}, fmt.Errorf("sshsource: ssh-keyscan %s: %w", result.Address, err)
	}
	if len(offered) == 0 {
		result.Status = Failed
		result.Reason = withDetail(fmt.Sprintf(
			"cannot obtain the host keys: ssh-keyscan returned none (exit status %d)", scanned.Status), oneLine(scanned.Stderr))
		return result, nil
	}

	// Every key is compared with the record for its type. A changed or
	// revoked key blocks the connection before any confirmation counts.
	recordedOf := make(map[string][]knownKey)
	for _, key := range recorded {
		recordedOf[key.Type] = append(recordedOf[key.Type], key)
	}
	var unknown, changed []hostKey
	var changedRecorded []knownKey
	var reasons []string
	for _, key := range offered {
		state, plain := classify(key, recordedOf[key.Type])
		switch state {
		case keyRevoked:
			changed = append(changed, key)
			reasons = append(reasons, fmt.Sprintf("the %s key is revoked in known_hosts", key.Type))
		case keyChanged:
			changed = append(changed, key)
			changedRecorded = append(changedRecorded, plain...)
			reasons = append(reasons, fmt.Sprintf("the %s key differs from the one recorded in known_hosts", key.Type))
		case keyUnknown:
			unknown = append(unknown, key)
		}
	}
	// A different algorithm does not turn a known host into a first visit.
	if len(changed) == 0 && len(recorded) > 0 && len(unknown) == len(offered) {
		changed = offered
		changedRecorded = recorded
		reasons = append(reasons, "no offered host key matches the recorded server")
	}
	if len(changed) > 0 {
		result.Status, result.Keys, result.Recorded = ChangedKey, fingerprints(changed), recordedFingerprints(changedRecorded)
		result.Reason = strings.Join(reasons, "; ") + "; the connection is blocked"
		result.RemoveCommand = removeCommand(result.Address, port)
		return result, nil
	}

	// A key without a record is written only after the confirmation of
	// exactly the keys that wait for it; without it nothing is written and
	// no password is sent.
	if len(unknown) > 0 {
		result.Keys = fingerprints(unknown)
		if !consent.covers(result.Address, unknown) {
			result.Status = UnknownKey
			result.Reason = "the server offers keys that known_hosts does not record: confirm their type and SHA256 fingerprint before the password is sent"
			return result, nil
		}
		if err := saveConsent(ctx, opt.KnownHosts, result.Address, unknown, recorded); err != nil {
			return Result{}, fmt.Errorf("sshsource: %s: %w", opt.KnownHosts, err)
		}
	}

	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	if remote.longRunning {
		ctx = operationCtx
	}
	outcome, err := sys.connect(ctx, connectRequest{
		Host: host, Port: port, Login: src.Login, Password: src.Password,
		KnownHosts: opt.KnownHosts, Timeout: timeout,
		Command: remote.command, Stdin: remote.stdin, NoTTY: remote.noTTY,
	})
	if err != nil {
		if ctx.Err() != nil {
			return Result{}, ctx.Err()
		}
		return Result{}, fmt.Errorf("sshsource: %w", err)
	}
	return describe(result, outcome), nil
}

// describe turns the end of the connection into the result: the status of
// sshpass, which passes ssh's own status through, and what they wrote to
// standard error. remove is the ssh-keygen -R command for the address.
func describe(result Result, outcome utilityOutput, login, password, remove string) Result {
	result.Status = Failed
	detail := oneLine(redact(outcome.Stderr, password))
	switch {
	case outcome.Status == 0:
		result.OK, result.Status = true, OK
	case outcome.Status == sshpassWrongPassword:
		result.Failure = FailureAuth
		result.Reason = fmt.Sprintf("authorization failed: the server rejected the password of %s", login)
	case outcome.Status == sshpassHostKeyUnknown, outcome.Status == sshpassHostKeyChanged,
		strings.Contains(outcome.Stderr, "Host key verification failed"):
		result.Status = ChangedKey
		result.RemoveCommand = remove
		result.Reason = "host key verification failed: the key offered during the connection is not recorded in known_hosts. " +
			"After checking the fingerprint, run as the service user: " + remove
	case strings.Contains(outcome.Stderr, "Permission denied"):
		result.Failure = FailureAuth
		result.Reason = withDetail(fmt.Sprintf(
			"authorization failed: the server did not accept the password of %s", login), detail)
	case outcome.Status == sshFailure:
		result.Reason = withDetail("connection failed", detail)
	case outcome.Status < 0:
		result.Reason = "sshpass was terminated by a signal"
	default:
		result.Reason = withDetail(fmt.Sprintf("sshpass ended with status %d", outcome.Status), detail)
	}
	return result
}

// normalize validates the source and gives its canonical form: the address
// as four decimal octets and the port.
func normalize(src Source) (host string, port int, err error) {
	ip := net.ParseIP(src.Host)
	if ip == nil || ip.To4() == nil || strings.Contains(src.Host, ":") {
		return "", 0, fmt.Errorf("sshsource: %q is not an IPv4 address", src.Host)
	}
	port = portOf(src.Port)
	if port < 1 || port > 65535 {
		return "", 0, fmt.Errorf("sshsource: port %d is neither %d nor a number from 1 to 65535", src.Port, DefaultPort)
	}
	if !isLogin(src.Login) {
		return "", 0, fmt.Errorf("sshsource: %q is not a valid login: 1 to 32 letters, digits, _, - and ., starting with a letter or _", src.Login)
	}
	if err := checkPassword(src.Password); err != nil {
		return "", 0, fmt.Errorf("sshsource: %w", err)
	}
	return ip.To4().String(), port, nil
}

// isLogin reports whether login is a name that can be given to ssh as one
// argument and nothing else: no shell syntax, no address, no option.
func isLogin(login string) bool {
	if len(login) == 0 || len(login) > 32 {
		return false
	}
	for i := 0; i < len(login); i++ {
		c := login[i]
		switch {
		case 'a' <= c && c <= 'z', 'A' <= c && c <= 'Z', '0' <= c && c <= '9', c == '_', c == '-', c == '.':
		default:
			return false
		}
	}
	first := login[0]
	return 'a' <= first && first <= 'z' || 'A' <= first && first <= 'Z' || first == '_'
}

// checkPassword refuses what cannot reach sshpass through its pipe and the
// pseudo-terminal it gives ssh: nothing, more than the bound, a newline that
// would end the password early, and a control character the terminal would
// take as a command. The message never quotes the password.
func checkPassword(password string) error {
	switch {
	case password == "":
		return errors.New("the password is empty")
	case len(password) > MaxPasswordLen:
		return fmt.Errorf("the password is longer than %d bytes", MaxPasswordLen)
	}
	for i := 0; i < len(password); i++ {
		if password[i] < 0x20 || password[i] == 0x7f {
			return errors.New("the password contains a control character")
		}
	}
	return nil
}

// covers reports whether the consent confirms exactly the keys that wait
// for it, for the address they are shown for.
func (c *Consent) covers(address string, unknown []hostKey) bool {
	if c == nil || c.Address != address || len(c.Keys) != len(unknown) {
		return false
	}
	waiting := make(map[Key]int)
	for _, key := range unknown {
		waiting[key.fingerprint()]++
	}
	for _, key := range c.Keys {
		if waiting[key] == 0 {
			return false
		}
		waiting[key]--
	}
	return true
}

// portOf is the port of a source: the default for one that names none.
func portOf(port int) int {
	if port == 0 {
		return DefaultPort
	}
	return port
}

// address is the name known_hosts gives the server: the address alone for
// the default port, "[address]:port" otherwise.
func address(host string, port int) string {
	if port == DefaultPort {
		return host
	}
	return "[" + host + "]:" + fmt.Sprint(port)
}

// removeCommand is what the administrator runs as the service user to drop
// the record of the server from known_hosts: the form of ssh-keygen -R
// follows the address.
func removeCommand(address string, port int) string {
	if port == DefaultPort {
		return "ssh-keygen -R " + address
	}
	return "ssh-keygen -R '" + address + "'"
}

// fingerprints are the keys as they are shown, each once, in a fixed order.
func fingerprints(keys []hostKey) []Key {
	shown := make([]Key, 0, len(keys))
	for _, key := range keys {
		shown = append(shown, key.fingerprint())
	}
	return uniqueKeys(shown)
}

// recordedFingerprints are recorded keys as they are shown.
func recordedFingerprints(keys []knownKey) []Key {
	shown := make([]Key, 0, len(keys))
	for _, key := range keys {
		shown = append(shown, (hostKey{Type: key.Type, Blob: key.Blob}).fingerprint())
	}
	return uniqueKeys(shown)
}

func uniqueKeys(keys []Key) []Key {
	seen := make(map[Key]bool, len(keys))
	unique := keys[:0]
	for _, key := range keys {
		if !seen[key] {
			seen[key] = true
			unique = append(unique, key)
		}
	}
	sort.Slice(unique, func(i, j int) bool {
		if unique[i].Type != unique[j].Type {
			return unique[i].Type < unique[j].Type
		}
		return unique[i].SHA256 < unique[j].SHA256
	})
	return unique
}

// homeDir is the home directory of the service user: $HOME, or the passwd
// entry.
func homeDir() (string, error) {
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		return home, nil
	}
	if current, err := user.Current(); err == nil && current.HomeDir != "" {
		return current.HomeDir, nil
	}
	return "", errors.New("the home directory of the service user is not found")
}

// oneLine makes a diagnosis out of what a utility wrote: one line of
// printable text, bounded. The output of a server is not a log.
func oneLine(text string) string {
	text = strings.Join(strings.Fields(text), " ")
	text = strings.Map(func(r rune) rune {
		if unicode.IsPrint(r) {
			return r
		}
		return -1
	}, text)
	if runes := []rune(text); len(runes) > reasonDetailLen {
		text = string(runes[:reasonDetailLen]) + "..."
	}
	return text
}

// redact removes the password from a diagnosis, should a utility ever echo it.
func redact(text, password string) string {
	if password != "" {
		text = strings.ReplaceAll(text, password, "***")
	}
	return text
}

func withDetail(text, detail string) string {
	if detail == "" {
		return text
	}
	return text + ": " + detail
}

// Compare again inside the lock. A simultaneous confirmation for this
// address must not silently add a second, conflicting key.
func saveConsent(ctx context.Context, path, address string, keys []hostKey, before []knownKey) error {
	trustMu.Lock()
	defer trustMu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	current, err := readKnownHosts(path, address)
	if err != nil {
		return err
	}
	if len(current) != len(before) {
		return errors.New("known_hosts changed during confirmation; check again")
	}
	for i, k := range current {
		old := before[i]
		if k.Type != old.Type || k.Revoked != old.Revoked || string(k.Blob) != string(old.Blob) {
			return errors.New("known_hosts changed during confirmation; check again")
		}
	}
	return appendKnownHosts(path, address, keys)
}

// FailureKind refines Failed when the remote operation identifies the cause.
type FailureKind string

const (
	FailureAuth         FailureKind = "authorization"
	FailureAbsent       FailureKind = "absent"
	FailureNotDirectory FailureKind = "not_directory"
	FailureDenied       FailureKind = "denied"
)
