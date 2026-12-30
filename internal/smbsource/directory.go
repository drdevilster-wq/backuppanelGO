package smbsource

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"strings"
	"time"
	"unicode/utf8"
)

// errDirDenied is the read of a directory the login has no permission to
// enter or list, and errDirNotDirectory the read of a name that is not a
// directory: a file, or a symbolic link, which the check never follows.
var (
	errDirDenied       = errors.New("the name cannot be entered or read: permission denied")
	errDirNotDirectory = errors.New("the name is not a directory")
)

// DefaultCheckTimeout bounds one directory check when the context of the
// caller carries no nearer deadline. The mount has its own timeout. Nothing is read in the background once the check returns: the
// read is waited for, and the mount comes down before CheckDirectory
// returns.
const DefaultCheckTimeout = 15 * time.Second

// MaxSubdirLen bounds a subdirectory of the share in bytes: the bound of a
// path on the host, and of the input of the walk.
const MaxSubdirLen = 4096

// DirStatus is how a directory check ended.
type DirStatus string

const (
	DirOK            DirStatus = "ok"            // entered and read; Empty says whether it holds an entry
	DirDenied        DirStatus = "denied"        // the share refuses the login the permission to the directory or to a directory above it
	DirAbsent        DirStatus = "absent"        // nothing of that name is in the share
	DirNotADirectory DirStatus = "not_directory" // something else of the name is there: a file, or a link, which is never followed
	DirError         DirStatus = "error"         // the share, the mount or the host did not answer as expected
)

// DirResult reports one directory check. None of its fields carries the
// password.
type DirResult struct {
	OK     bool // Status is DirOK
	Status DirStatus
	Empty  bool   // DirOK: the directory has no entry at all, hidden ones included: there is nothing to back up
	Reason string // why the status is not DirOK, fit for the journal and the interface; it never quotes the subdirectory
	Err    error  `json:"-"` // the error underneath, for the journal; the reasons carry none of it
}

// dirWalk is the one read the check makes of the mounted share: whether a
// directory of it holds at least one entry, hidden ones included, read
// without sorting and without descending into anything. It is the step the
// host gives, and the seam the tests give a stub of.
type dirWalk func(ctx context.Context, root, subdir string) (empty bool, err error)

// CheckDirectory mounts the share the way With does, one temporary
// read-only mount that comes down again whatever the outcome, and looks at
// one directory of it: whether it can be entered and read. Nothing is
// copied, counted, previewed or written, and the directory is not
// descended into: at most one entry is read, without sorting, hidden ones
// included.
//
// The subdirectory is relative to the root of the share and names the root
// itself when it is empty. It may not be absolute, may not carry . or ..
// or an empty component, and may not carry NUL or a control character; a
// symbolic link in its way is never followed, whatever it points at.
//
// A nil error means the check ran and the result says how it ended: DirOK
// is the success, and Empty says that the directory has no entry at all.
// DirDenied, DirAbsent, DirNotADirectory and DirError are outcomes of its
// own kind each. An error means the check could not run or decide: the
// source or the subdirectory is invalid, the mount could not be made or
// did not come down cleanly, or the context ended — Canceled and
// DeadlineExceeded tell a cancellation from the timeout of the check. On
// every system but Linux the error is ErrUnsupported.
func CheckDirectory(ctx context.Context, src Source, subdir string) (DirResult, error) {
	return runDirectory(ctx, src, subdir, readShareDirectory)
}

func runDirectory(ctx context.Context, src Source, subdir string, walk dirWalk) (DirResult, error) {
	if ctx == nil {
		return DirResult{}, errors.New("smbsource: nil context")
	}
	if err := ctx.Err(); err != nil {
		return DirResult{}, err
	}
	opt := DefaultOptions()
	sys, err := hostSystem(opt)
	if err != nil {
		return DirResult{}, fmt.Errorf("smbsource: %w", err)
	}
	return checkDirectorySys(ctx, src, subdir, opt, sys, walk)
}

// checkDirectorySys is With with the layer and the read given: the rules
// are the same on every host and in the tests, only the calls differ. The
// read has a separate timeout after mounting. It is synchronous, so
// nothing of it runs once CheckDirectory returned, and the mount is taken
// down again whatever the outcome was.
func checkDirectorySys(ctx context.Context, src Source, subdir string, opt Options, sys system, walk dirWalk) (DirResult, error) {
	if err := checkSubdir(subdir); err != nil {
		return DirResult{}, fmt.Errorf("smbsource: %w", err)
	}
	if _, _, err := normalize(src); err != nil {
		return DirResult{}, err
	}
	var res DirResult
	err := with(ctx, func(ctx context.Context, root string) error {
		cctx, cancel := context.WithTimeout(ctx, DefaultCheckTimeout)
		defer cancel()
		empty, err := walk(cctx, root, subdir)
		if cctx.Err() != nil {
			return cctx.Err()
		}
		res, err = describeDirectory(empty, err)
		return err
	}, func() (*Session, error) { return openWith(ctx, src, opt, sys) })
	if err != nil {
		return DirResult{}, err
	}
	return res, nil
}

// describeDirectory is the read as a result: every refusal of the walk is
// an outcome of its own kind, and a context that ended is an error of the
// check itself, not an outcome of it.
func describeDirectory(empty bool, err error) (DirResult, error) {
	if err == nil {
		return DirResult{OK: true, Status: DirOK, Empty: empty}, nil
	}
	switch {
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return DirResult{}, err
	case errors.Is(err, errDirDenied):
		return DirResult{
			Status: DirDenied,
			Reason: "cannot read the directory of the share: the login lacks the permission to it or to a directory above it",
			Err:    err,
		}, nil
	case errors.Is(err, fs.ErrNotExist):
		return DirResult{
			Status: DirAbsent,
			Reason: "the directory does not exist in the share",
			Err:    err,
		}, nil
	case errors.Is(err, errDirNotDirectory):
		return DirResult{
			Status: DirNotADirectory,
			Reason: "the path is not a directory in the share: something else of the name is there, and a symbolic link is never followed",
			Err:    err,
		}, nil
	default:
		return DirResult{
			Status: DirError,
			Reason: "cannot read the directory of the share",
			Err:    err,
		}, nil
	}
}

// checkSubdir refuses what is not one relative path under the root of the
// share: nothing, which names the root itself, or names separated by /,
// none of them empty, . or .. . Everything else is data: spaces inside,
// letters of any alphabet, and a backslash, which is one character of a
// name like any other on the mount. The message never quotes the
// subdirectory.
func checkSubdir(subdir string) error {
	switch {
	case subdir == "":
		return nil
	case len(subdir) > MaxSubdirLen:
		return fmt.Errorf("the subdirectory is longer than %d bytes", MaxSubdirLen)
	case !utf8.ValidString(subdir):
		return errors.New("the subdirectory is not valid UTF-8")
	}
	if err := checkControl(subdir, "the subdirectory"); err != nil {
		return err
	}
	if strings.HasPrefix(subdir, "/") {
		return errors.New("the subdirectory is not relative: it must not start with /")
	}
	for _, part := range strings.Split(subdir, "/") {
		switch part {
		case ".":
			return errors.New("the subdirectory carries . as a component")
		case "..":
			return errors.New("the subdirectory carries .. as a component")
		case "":
			return errors.New("the subdirectory carries an empty component: a doubled or a trailing slash")
		}
	}
	return nil
}

// ValidateDirectory checks share parameters and the relative path offline.
func ValidateDirectory(src Source, subdir string) error {
	if err := Validate(src); err != nil {
		return err
	}
	return checkSubdir(subdir)
}
