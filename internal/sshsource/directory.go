package sshsource

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

// MaxPathLen bounds a source path in bytes: the PATH_MAX of Linux, and a
// bound on the input of the directory script.
const MaxPathLen = 4096

// The statuses of the directory script, one class of outcome each. ssh
// passes the status of the remote command through unchanged, so they reach
// this process as they are. They are chosen apart from what the shell of
// the server (1, 2, 126, 127), sshpass (1 to 7, with 5 to 7 of its own) and
// ssh (255) report: the directory script uses 8 to 14 and 90.
const (
	dirOK           = 0
	dirNoRsync      = 8  // rsync is not in the PATH of the login, or is not executable
	dirNotFound     = 9  // nothing of that name exists
	dirNotDirectory = 10 // it exists, but it is not a directory
	dirCannotEnter  = 11 // a directory that cannot be entered: a permission, or an error of the file system
	dirCannotRead   = 12 // it was entered, but its entries cannot be read
	dirNoFind       = 14
	dirEmpty        = 13 // it was entered and listed, and has no entry at all
	dirNoInput      = 90 // the input of the script is not what CheckDirectory writes
	pathPieceLen    = 4  // bytes of one line of the packed path: fewer than the shortest form of the word sshpass listens for
)

// checkDirectoryScript is what the connection runs in place of true: a
// fixed POSIX sh script. It reads the path of the directory from the
// standard input and does nothing but look at that directory. The path is
// never part of the command: it is data, read by read, assembled in one
// variable, compared by test and given to cd in double quotes. There is no
// eval, no unquoted expansion, and nothing is written on the server.
//
// GNU find stops on the first direct entry, including hidden names.
// No user path is interpolated into the command or printed.
const checkDirectoryScript = `IFS= read -r n || exit 90
case $n in ''|*[!0-9]*) exit 90 ;; esac
[ "$n" -gt 0 ] || exit 90
d=
got=0
while [ "$got" -lt "$n" ]; do
	IFS= read -r piece || exit 90
	d=$d$piece
	got=$((got + 1))
done
rs=$(command -v rsync 2>/dev/null) && [ -f "$rs" ] && [ -x "$rs" ] || { echo rsync-missing >&2; exit 8; }
{ [ -e "$d" ] || [ -L "$d" ]; } || { echo not-found >&2; exit 9; }
[ -d "$d" ] || { echo not-a-directory >&2; exit 10; }
cd "$d" 2>/dev/null || { echo cannot-enter >&2; exit 11; }
command -v find >/dev/null 2>&1 || exit 14
entry=$(find . -mindepth 1 -maxdepth 1 -printf x -quit 2>/dev/null) || { echo cannot-read >&2; exit 12; }
if [ "$entry" = x ]; then echo nonempty; exit 0; fi
echo empty
exit 13
`

// directoryCommand is the connection of CheckDirectory: the fixed script,
// which reads the path from the standard input, and no terminal on the
// server, so that the standard input is the input of the script and is not
// echoed back by a terminal of the server.
func directoryCommand(path string) remoteCommand {
	return remoteCommand{command: checkDirectoryScript, stdin: packDirectoryPath(path), noTTY: true}
}

// CheckDirectory connects to the source the way a backup would and looks at
// one directory of it: whether rsync is there for the login, and whether
// the directory exists, can be entered and listed. Nothing is copied,
// counted, previewed or written on the server, and the directory is not
// descended into.
//
// The path is one absolute path: it starts with /, has no ~ in place of
// the home directory, no NUL, no control character and no component . or
// .. . Spaces, quotes and letters of any alphabet are data like any other.
// The path never becomes part of the command that runs on the server: it
// travels in the standard input of the connection, one short line at a
// time, apart from the password, which sshpass keeps in its own descriptor.
// The keys are verified, the consent is asked for and the password is sent
// exactly as in Check, and UnknownKey and ChangedKey mean the same here.
//
// A nil error means the check ran and Result says how it ended; Result.OK
// is the success, and Result.Empty says that the directory has no entry at
// all, hidden ones included. An error means the check could not run or
// decide: the source or the path is invalid, a utility is missing,
// known_hosts cannot be read or written, or the context ended.
func CheckDirectory(ctx context.Context, src Source, path string, consent *Consent) (Result, error) {
	if ctx == nil {
		return Result{}, errors.New("sshsource: nil context")
	}
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	if err := checkDirectoryPath(path); err != nil {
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
	return checkDirectoryWith(ctx, src, path, consent, opt, sys)
}

// checkDirectoryWith is checkWith for the directory: the path is refused
// before anything runs, then the same rules and the same early outcomes as
// in Check, with the fixed script in place of true.
func checkDirectoryWith(ctx context.Context, src Source, path string, consent *Consent, opt Options, sys system) (Result, error) {
	if err := checkDirectoryPath(path); err != nil {
		return Result{}, err
	}
	return checkWithCommand(ctx, src, consent, opt, sys, directoryCommand(path), func(result Result, outcome utilityOutput) Result {
		return describeDirectory(result, outcome, src.Login, src.Password, removeCommand(result.Address, portOf(src.Port)))
	})
}

// describeDirectory is describe for the directory: the statuses of the
// script are read first, then the ones ssh and sshpass report, which mean
// the same as for Check.
func describeDirectory(result Result, outcome utilityOutput, login, password, remove string) Result {
	result.Status = Failed
	detail := oneLine(redact(outcome.Stderr, password))
	switch outcome.Status {
	case dirOK:
		if strings.TrimSpace(string(outcome.Stdout)) != "nonempty" {
			result.Reason = "source did not confirm the directory check"
			return result
		}
		result.OK, result.Status = true, OK
	case dirNoRsync:
		result.Reason = withDetail("rsync is not in the PATH of the login on the source", detail)
	case dirNotFound:
		result.Failure = FailureAbsent
		result.Reason = withDetail("the directory does not exist on the source", detail)
	case dirNotDirectory:
		result.Failure = FailureNotDirectory
		result.Reason = withDetail("the path is not a directory on the source", detail)
	case dirCannotEnter:
		result.Failure = FailureDenied
		result.Reason = withDetail("cannot enter the directory on the source: the login lacks the permission to it or to a directory above it", detail)
	case dirCannotRead:
		result.Reason = withDetail("cannot read the entries of the directory on the source: the login lacks the permission", detail)
	case dirNoFind:
		result.Reason = "find is unavailable on the source"
	case dirEmpty:
		if strings.TrimSpace(string(outcome.Stdout)) != "empty" {
			result.Reason = "source did not confirm the empty directory"
			return result
		}
		result.OK, result.Status, result.Empty = true, OK, true
	case dirNoInput:
		result.Reason = "the directory check could not deliver the path to the source"
	default:
		return describe(result, outcome, login, password, remove)
	}
	return result
}

// checkDirectoryPath refuses what is not one absolute path. The message
// never quotes the path: a reason goes to the journal, and the path is the
// data of the administrator, not a secret, but not for the log either.
func checkDirectoryPath(path string) error {
	var err error
	switch {
	case path == "":
		err = errors.New("the path is empty")
	case path == "~" || strings.HasPrefix(path, "/~"):
		err = errors.New("the path carries ~ in place of the home directory")
	case len(path) > MaxPathLen:
		err = fmt.Errorf("the path is longer than %d bytes", MaxPathLen)
	case path[0] != '/':
		err = errors.New("the path is not absolute: it must start with /")
	}
	if err == nil {
		err = checkPathBytes(path)
	}
	if err == nil {
		err = checkPathParts(path)
	}
	if err != nil {
		return fmt.Errorf("sshsource: %w", err)
	}
	return nil
}

// checkPathBytes refuses NUL, which cannot be a byte of a file name, and
// the control characters, which a terminal, a log or a form would take for
// something else.
func checkPathBytes(path string) error {
	for i := 0; i < len(path); i++ {
		if c := path[i]; c == 0 {
			return errors.New("the path contains NUL")
		} else if c < 0x20 || c == 0x7f {
			return fmt.Errorf("the path contains a control character at byte %d", i)
		}
	}
	return nil
}

// checkPathParts refuses the components . and .., and the empty one that a
// doubled or a trailing slash leaves behind.
func checkPathParts(path string) error {
	if path == "/" {
		return nil
	}
	for _, part := range strings.Split(path[1:], "/") {
		switch part {
		case ".":
			return errors.New("the path carries . as a component")
		case "..":
			return errors.New("the path carries .. as a component")
		case "":
			return errors.New("the path carries an empty component: a doubled or a trailing slash")
		}
	}
	return nil
}

// packDirectoryPath is the path as the directory script reads it: the
// number of the lines, then the path in lines of at most pathPieceLen
// bytes. The standard input of ssh is a pseudo-terminal that sshpass
// watches for the prompt of the password, and what is written to it may
// come back; a line of four bytes cannot spell the word it listens for.
// The bytes of one character are never split, so that the path is valid
// UTF-8 on the server as it was here.
func packDirectoryPath(path string) string {
	var text strings.Builder
	pieces := 0
	for len(path) > 0 {
		n := len(path)
		if n > pathPieceLen {
			n = pathPieceLen
		}
		for n > 1 && n < len(path) && !utf8Start(path[n]) { // end the line where a character begins
			n--
		}
		text.WriteString(path[:n])
		path = path[n:]
		text.WriteByte('\n')
		pieces++
	}
	return fmt.Sprint(pieces) + "\n" + text.String()
}

// utf8Start reports whether b is the first byte of a UTF-8 character.
func utf8Start(b byte) bool { return b&0xc0 != 0x80 }

// ValidateDirectory checks connection parameters and the path offline.
func ValidateDirectory(src Source, path string) error {
	if _, _, err := normalize(src); err != nil {
		return err
	}
	return checkDirectoryPath(path)
}
