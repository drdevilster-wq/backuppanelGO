// Package smbsource mounts one configured SMB share read-only for the time
// of one panel operation, on Linux, through mount.cifs of cifs-utils, and
// takes the mount down again.
//
// The share is an IPv4 address, a login, a password and the name of one
// share, without a path: a subdirectory is not part of this step. The
// server is reached on port 445 only, with SMB 3.0 or later, without a
// domain, read-only, with nosuid, nodev and noexec, and with nosharesock,
// so that every mount keeps a socket of its own and shares nothing with
// another operation. The password reaches mount.cifs through a
// credentials file of mode 0600 that lies next to the mount point, never
// inside it, and that is removed the moment mount.cifs ends, whatever its
// outcome: it is never an argument, an environment variable, a log line or
// an error.
//
// Every operation gets a directory of its own under the protected
// /run/backup-panel/smb, made for it alone. At its end — success, error or
// cancellation — the mount the operation made is unmounted without force,
// and the directories are removed only when they are the ones the
// operation made and they are empty. A mount that is busy, and anything at
// the mount point the operation did not make, is left where it is and
// reported, never removed. fstab is neither read nor changed, no shell
// takes part, and nothing of other operations is touched: what earlier
// operations left behind is for a later step.
package smbsource

import (
	"context"
	"errors"
	"fmt"
	"net"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/drdevilster-wq/backuppanelGO/internal/target"
)

const (
	// DefaultBase is the protected directory every operation gets a
	// directory of its own under.
	DefaultBase = "/run/backup-panel/smb"
	// Port is the only port the server is reached on.
	Port = 445
	// Version is the SMB dialect asked for: 3.0 and later.
	Version = "vers=3"
	// MountFlags are the per-mount options mount.cifs is given and the
	// mount table shows for the mount: read-only, and nothing on it may
	// raise privileges, be a device or be executed.
	MountFlags = "ro,nosuid,nodev,noexec"
	// NoShareSocket keeps every mount on a socket of its own: no operation
	// shares a connection or a session with another.
	NoShareSocket = "nosharesock"
	// DefaultMountTimeout bounds mount.cifs and the verification of the
	// mount when Options.MountTimeout is zero.
	DefaultMountTimeout = 15 * time.Second
	// DefaultCleanupTimeout bounds the unmount and the removal of what the
	// operation made when Options.CleanupTimeout is zero: a budget of its
	// own, whatever became of the context of the operation.
	DefaultCleanupTimeout = 15 * time.Second
	// MaxLoginLen bounds the login in bytes: mount.cifs reads it from one
	// line of the credentials file and hands it on as one mount option.
	MaxLoginLen = 64
	// MaxPasswordLen bounds the password in bytes: mount.cifs reads the
	// credentials file in lines and bounds the value, and beyond this
	// bound a password could be cut instead of delivered whole.
	MaxPasswordLen = 120
	// MaxShareLen bounds the name of the share in characters.
	MaxShareLen = 80

	operationPrefix = "op-"  // of the name of the directory of an operation
	operationRandom = 16     // random bytes in that name, as hexadecimal
	mountPointName  = "mnt"  // the mount point, inside the directory of the operation
	credName        = "cred" // the credentials file, next to the mount point and never inside it
	reasonDetailLen = 200    // runes of the output of mount.cifs that a reason may quote
)

// Source is one configured SMB source.
type Source struct {
	Host     string // IPv4 address
	Login    string // the account on the server, without a domain
	Password string `json:"-"` // its password: a secret. It reaches mount.cifs through the credentials file only
	Share    string // the name of the one share, without a path
}

// String names the source without its password, so that formatting a Source
// leaks nothing.
func (s Source) String() string { return s.Login + "@" + s.Host + "/" + s.Share }

// GoString is String for the %#v verb.
func (s Source) GoString() string { return s.String() }

// Validate reports why the source cannot be mounted, or nil. The message
// never carries the password.
func Validate(src Source) error {
	_, _, err := normalize(src)
	return err
}

// normalize validates the source and gives its canonical form: the address
// as four decimal octets, and the service as the mount table names it.
func normalize(src Source) (host, unc string, err error) {
	ip := net.ParseIP(src.Host)
	if ip == nil || ip.To4() == nil || strings.Contains(src.Host, ":") {
		return "", "", fmt.Errorf("smbsource: %q is not an IPv4 address", src.Host)
	}
	if err := checkLogin(src.Login); err != nil {
		return "", "", fmt.Errorf("smbsource: %w", err)
	}
	if err := checkPassword(src.Password); err != nil {
		return "", "", fmt.Errorf("smbsource: %w", err)
	}
	if err := checkShare(src.Share); err != nil {
		return "", "", fmt.Errorf("smbsource: %w", err)
	}
	host = ip.To4().String()
	return host, "//" + host + "/" + src.Share, nil
}

// loginSeparators are what a login may not carry: mount.cifs takes a
// backslash, a slash or an @ for a domain and a percent sign for a
// password, a colon or a semicolon ends a value of the //server/share
// form, and the kernel reads the mount options up to a comma and an equal
// sign.
const loginSeparators = `\/%:@;,=`

// checkLogin refuses what cannot be one line of the credentials file and
// one username at once: nothing, more than the bound, bytes that are not
// text, a control character, a space at either end, and the separators
// mount.cifs or the kernel would read.
func checkLogin(login string) error {
	switch {
	case login == "":
		return errors.New("the login is empty")
	case len(login) > MaxLoginLen:
		return fmt.Errorf("the login is longer than %d bytes", MaxLoginLen)
	case !utf8.ValidString(login):
		return errors.New("the login is not valid UTF-8")
	}
	if err := checkControl(login, "the login"); err != nil {
		return err
	}
	if login[0] == ' ' || login[len(login)-1] == ' ' {
		return errors.New("the login starts or ends with a space")
	}
	if i := strings.IndexAny(login, loginSeparators); i >= 0 {
		return fmt.Errorf("the login carries %q at byte %d: a domain, a password, an option or a list cannot be part of it", login[i], i)
	}
	return nil
}

// checkPassword refuses what cannot be delivered whole through a line of
// the credentials file: nothing, more than the bound, a control character
// (a newline would end the line, NUL the value), and a space at either
// end, which the line may be stripped of. Everything else is data: spaces
// inside, letters of any alphabet, commas, quotes and $.
func checkPassword(password string) error {
	switch {
	case password == "":
		return errors.New("the password is empty")
	case len(password) > MaxPasswordLen:
		return fmt.Errorf("the password is longer than %d bytes", MaxPasswordLen)
	}
	if err := checkControl(password, "the password"); err != nil {
		return err
	}
	if password[0] == ' ' || password[len(password)-1] == ' ' {
		return errors.New("the password starts or ends with a space, which mount.cifs may cut off a line of the credentials file")
	}
	return nil
}

// shareSeparators are what the name of a share may not carry: mount.cifs
// splits the //server/share/prefix form of the service at slashes and
// turns backslashes into them, and reads ; : @ and % as the marks of a
// domain, a password and an account before the server.
const shareSeparators = `/\:;@%`

// checkShare refuses what is not the name of one share: nothing, bytes
// that are not text, more than the bound, a control character, a space at
// either end, the separators of the service, and the two names of a
// directory. Everything else is data: spaces inside, letters of any
// alphabet and $, which marks a hidden share.
func checkShare(share string) error {
	switch {
	case share == "":
		return errors.New("the share is empty")
	case !utf8.ValidString(share):
		return errors.New("the share name is not valid UTF-8")
	case utf8.RuneCountInString(share) > MaxShareLen:
		return fmt.Errorf("the share name is longer than %d characters", MaxShareLen)
	case share == "." || share == "..":
		return errors.New("the share name is a directory, not a share")
	}
	if err := checkControl(share, "the share name"); err != nil {
		return err
	}
	if share[0] == ' ' || share[len(share)-1] == ' ' {
		return errors.New("the share name starts or ends with a space")
	}
	if i := strings.IndexAny(share, shareSeparators); i >= 0 {
		return fmt.Errorf("the share name carries %q at byte %d: a path, an address or an account cannot be part of it", share[i], i)
	}
	return nil
}

// checkControl refuses NUL, which cannot be a byte of a value, and the
// control characters, which a credentials file, the mount table, a
// terminal or a log would take for something else.
func checkControl(text, what string) error {
	for i := 0; i < len(text); i++ {
		if c := text[i]; c < 0x20 || c == 0x7f {
			return fmt.Errorf("%s contains a control character at byte %d", what, i)
		}
	}
	return nil
}

// Kind says what a Failure is about, for the interface and the journal.
type Kind string

const (
	KindAuthorization Kind = "authorization" // the server refused the login, the password or the share
	KindNotFound      Kind = "not_found"     // the server has no share of that name
	KindUnreachable   Kind = "unreachable"   // the server cannot be reached on port 445
	KindVersion       Kind = "version"       // the server does not speak SMB 3.0 or later
	KindTimeout       Kind = "timeout"       // mount.cifs, or the cleanup, did not finish in time
	KindCancelled     Kind = "cancelled"     // the context of the operation ended
	KindUtility       Kind = "utility"       // mount.cifs is missing, could not run, or ended without a known reason
	KindHost          Kind = "host"          // the host prevented the mount, its verification or the cleanup
)

// Failure is why an operation did not end cleanly. Reason is fit for the
// journal and the interface: it never carries the password. Left names
// what stays on the host for the administrator, each with why it stays.
type Failure struct {
	Kind   Kind     `json:"kind"`
	Reason string   `json:"reason"`
	Err    error    `json:"-"`              // the error underneath: the context's, the busy unmount's, or one of the system
	Left   []string `json:"left,omitempty"` // paths that stay, with why
}

// Error is the failure as one line.
func (e *Failure) Error() string {
	text := "smbsource: " + e.Reason
	if len(e.Left) > 0 {
		text += "; left on the host: " + strings.Join(e.Left, ", ")
	}
	return text
}

// Unwrap is the error underneath, so that errors.Is sees the context's.
func (e *Failure) Unwrap() error { return e.Err }

// Options are the paths of the host and the limits of one mount.
type Options struct {
	Base           string        // the protected directory every operation gets a directory of its own under: DefaultBase
	MountInfo      string        // the mount table: target.MountInfoPath
	MountCIFS      string        // the helper of cifs-utils, looked up in PATH: "mount.cifs"
	MountTimeout   time.Duration // for mount.cifs and the verification of the mount; DefaultMountTimeout when zero
	CleanupTimeout time.Duration // for the unmount and the removal, a budget of its own; DefaultCleanupTimeout when zero
}

// DefaultOptions are the paths of the real host.
func DefaultOptions() Options {
	return Options{Base: DefaultBase, MountInfo: target.MountInfoPath, MountCIFS: "mount.cifs"}
}

func (o Options) mountTimeout() time.Duration {
	if o.MountTimeout > 0 {
		return o.MountTimeout
	}
	return DefaultMountTimeout
}

func (o Options) cleanupTimeout() time.Duration {
	if o.CleanupTimeout > 0 {
		return o.CleanupTimeout
	}
	return DefaultCleanupTimeout
}

// checkOptions refuses what cannot name the directory of the credentials
// file and the mount table: the base must be one absolute clean path, and
// neither it nor the table may be empty or carry a comma, which would end
// the credentials= option, or a control character.
func checkOptions(opt Options) error {
	switch {
	case opt.Base == "":
		return errors.New("smbsource: the base directory is required")
	case !filepath.IsAbs(opt.Base) || filepath.Clean(opt.Base) != opt.Base || opt.Base == string(filepath.Separator):
		return fmt.Errorf("smbsource: %q is not an absolute, clean directory path", opt.Base)
	case strings.Contains(opt.Base, ","), opt.MountInfo == "", strings.Contains(opt.MountInfo, ","), opt.MountCIFS == "":
		return errors.New("smbsource: the base directory or the mount table carries a comma, or the helper is not named")
	}
	if err := checkControl(opt.Base, "the base directory"); err != nil {
		return fmt.Errorf("smbsource: %w", err)
	}
	return checkControl(opt.MountInfo, "the mount table path")
}

// kindOf is the Kind of an error of the context.
func kindOf(err error) Kind {
	if errors.Is(err, context.DeadlineExceeded) {
		return KindTimeout
	}
	return KindCancelled
}
