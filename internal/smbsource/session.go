package smbsource

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"strings"
	"sync"
)

// operationAttempts is how many names are tried for the directory of an
// operation before one of them is not taken.
const operationAttempts = 3

// Session is one temporary mount of one SMB share, held by one operation
// of the panel. Path is the root of the share for as long as the session
// is open; Close takes the mount down again and removes what the operation
// made. A Session must be closed, whatever the operation came to.
type Session struct {
	mu       sync.Mutex
	sys      system
	opt      Options
	label    string // login@host/share, for the journal
	unc      string // //host/share, as the mount table names the mount
	base     bound  // the protected base directory, held while the session lives
	op       bound  // the directory of the operation
	mpt      bound  // the mount point
	opName   string
	opPath   string
	point    string // the absolute path of the mount point
	opID     string // device and inode of the directory of the operation
	mptID    string // device and inode of the mount point
	mptDev   string // the device the mount point is seen on while nothing is mounted
	credPath string
	cred     bool   // the credentials file is still there
	ran      bool   // mount.cifs was started, so there may be a mount
	mountID  string // from the mount table, once the mount was verified
	closed   bool
	closeErr error
}

// Open mounts the share read-only, the way every operation of the panel
// uses it, and gives the session that holds the mount.
//
// A nil error means the mount is there and verified. The error is a
// *Failure that says what it was about and, should anything stay behind,
// what and why: a mount that is busy, or a directory that is not the one
// the operation made. Nothing of the operation is left behind silently,
// and the password is in none of them. An error that is not a *Failure
// means nothing was made: the source is invalid, the system is not Linux
// (ErrUnsupported), or the context had ended before.
//
// mount.cifs and the verification of the mount have a deadline of their
// own, MountTimeout from the call. When it passes, or when the context
// ends, mount.cifs is killed and waited for, and what it may have mounted
// is taken down before Open returns.
func Open(ctx context.Context, src Source) (*Session, error) {
	return OpenOptions(ctx, src, DefaultOptions())
}

// OpenOptions is Open with the paths of the host and the limits given.
func OpenOptions(ctx context.Context, src Source, opt Options) (*Session, error) {
	if ctx == nil {
		return nil, errors.New("smbsource: nil context")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if _, _, err := normalize(src); err != nil {
		return nil, err
	}
	sys, err := hostSystem(opt)
	if err != nil {
		return nil, fmt.Errorf("smbsource: %w", err)
	}
	return openWith(ctx, src, opt, sys)
}

// With mounts the share for one function and gives it the root of the
// share. The mount is taken down when the function returns, whatever it
// returned: the cleanup has a budget of its own, so a context that ended
// does not leave the mount behind. The errors of the function and of the
// cleanup are returned together.
func With(ctx context.Context, src Source, operation func(ctx context.Context, path string) error) error {
	return with(ctx, operation, func() (*Session, error) { return Open(ctx, src) })
}

// with is the one-call form over however the session is opened.
func with(ctx context.Context, operation func(context.Context, string) error, open func() (*Session, error)) (err error) {
	session, err := open()
	if err != nil {
		return err
	}
	defer func() {
		if closeErr := session.Close(); closeErr != nil {
			if err == nil {
				err = closeErr
			} else {
				err = errors.Join(err, closeErr)
			}
		}
	}()
	return operation(ctx, session.Path())
}

// Path is the root of the share: where the operation reads.
func (s *Session) Path() string { return s.point }

// Source names the share as the journal may: login@host/share, and no
// password.
func (s *Session) Source() string { return s.label }

// Close takes the mount down and removes what the operation made, within
// a budget of its own (CleanupTimeout, from the call that opened the
// session). Only the mount the operation made is unmounted, without force;
// only the directories the operation made are removed, and only when they
// are empty. A nil error means nothing is left. The error is a *Failure
// whose Left says what stays and why. Calling Close again returns the
// same error and does nothing.
func (s *Session) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return s.closeErr
	}
	s.closed = true
	// The failure is a *Failure: a nil one must not become a nil pointer in
	// an error.
	if failure := s.cleanup(); failure != nil {
		s.closeErr = failure
	}
	return s.closeErr
}

// openWith is Open over the given layer: the rules are the same on every
// system, only the calls differ.
func openWith(ctx context.Context, src Source, opt Options, sys system) (*Session, error) {
	if ctx == nil {
		return nil, errors.New("smbsource: nil context")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := sys.supported(); err != nil {
		return nil, err
	}
	host, unc, err := normalize(src)
	if err != nil {
		return nil, err
	}
	if err := checkOptions(opt); err != nil {
		return nil, err
	}
	helper, err := sys.helper(opt.MountCIFS)
	if err != nil {
		return nil, &Failure{Kind: KindUtility, Reason: err.Error()}
	}
	mctx, cancel := context.WithTimeout(ctx, opt.mountTimeout())
	defer cancel()

	s := &Session{sys: sys, opt: opt, unc: unc, label: src.Login + "@" + host + "/" + src.Share}
	// Whatever is made from here on is taken down again before a failure
	// is returned: the directory of the operation holds a credentials file
	// or a mount, or mount.cifs may have mounted without saying so.
	fail := func(kind Kind, reason string, err error) (*Session, error) {
		failure := &Failure{Kind: kind, Reason: reason, Err: err}
		if left := s.cleanup(); left != nil {
			failure.Left = left.Left
		}
		return nil, failure
	}

	base, err := sys.openBase(opt.Base)
	if err != nil {
		return fail(KindHost, fmt.Sprintf("cannot prepare the base directory %s: %v", opt.Base, err), nil)
	}
	s.base = base
	for attempt := 1; ; attempt++ {
		name, err := operationName()
		if err != nil {
			return fail(KindHost, err.Error(), nil)
		}
		op, err := base.makeDirectory(name, 0o700)
		if errors.Is(err, fs.ErrExist) && attempt < operationAttempts {
			continue
		}
		if err != nil {
			return fail(KindHost, fmt.Sprintf("cannot create a directory for the operation under %s: %v", opt.Base, err), nil)
		}
		s.op, s.opName = op, name
		break
	}
	s.opPath = filepath.Join(base.name(), s.opName)
	if s.opID, err = s.op.identity(); err != nil {
		return fail(KindHost, "cannot identify the directory of the operation: "+err.Error(), nil)
	}
	mountPoint, err := s.op.makeDirectory(mountPointName, 0o700)
	if err != nil {
		return fail(KindHost, fmt.Sprintf("cannot create the mount point %s: %v", s.opPath+"/"+mountPointName, err), nil)
	}
	s.mpt = mountPoint
	s.point = filepath.Join(s.opPath, mountPointName)
	s.credPath = filepath.Join(s.opPath, credName)
	if s.mptID, err = s.mpt.identity(); err != nil {
		return fail(KindHost, "cannot identify the mount point: "+err.Error(), nil)
	}
	if s.mptDev, err = s.mpt.device(); err != nil {
		return fail(KindHost, "cannot identify the mount point: "+err.Error(), nil)
	}
	if names, err := s.mpt.entries(); err != nil || len(names) != 0 {
		return fail(KindHost, "the mount point is not an empty directory of this operation", nil)
	}
	if err := s.op.writeFile(credName, credentials(src), 0o600); err != nil {
		return fail(KindHost, "cannot write the credentials file next to the mount point: "+err.Error(), nil)
	}
	s.cred = true

	out, runErr := sys.run(mctx, helper, mountCIFSArgs(unc, s.point, s.credPath), helperEnvironment())
	s.ran = true
	// The credentials file goes first, whatever came of the mount.
	if err := s.removeCredential(); err != nil {
		return fail(KindHost, "the credentials file could not be removed after the mount: "+err.Error(), nil)
	}
	if mctx.Err() != nil {
		return fail(kindOf(mctx.Err()), mountStopped(mctx.Err()), mctx.Err())
	}
	if runErr != nil {
		return fail(KindUtility, "mount.cifs could not run: "+redact(runErr.Error(), src.Password), runErr)
	}
	if out.Status != 0 {
		kind, reason := describe(out, src.Password)
		return fail(kind, reason, nil)
	}

	// Verify the mount: the mount table shows exactly the mount that was
	// asked for, and the mount point is seen on it.
	mounts, err := sys.readMounts(opt.MountInfo)
	if err != nil {
		return fail(KindHost, "mounted, but the mount table cannot be read: "+err.Error(), nil)
	}
	entry, reason := verifyMounted(mounts, s.point, unc)
	if reason != "" {
		return fail(KindHost, "mounted, but the verification failed: "+reason, nil)
	}
	mounted, err := s.op.directory(mountPointName)
	if err != nil {
		return fail(KindHost, "cannot open mounted directory: "+err.Error(), nil)
	}
	device, err := mounted.device()
	mounted.close()
	if err != nil {
		return fail(KindHost, "mounted, but the mount point cannot be inspected: "+err.Error(), nil)
	}
	if device != entry.Device {
		return fail(KindHost, fmt.Sprintf("mounted, but the verification failed: the mount point is seen on device %s while the mount is on %s", device, entry.Device), nil)
	}
	if mctx.Err() != nil {
		return fail(kindOf(mctx.Err()), "mounted, but the context ended before the mount could be handed over: "+mctx.Err().Error(), mctx.Err())
	}
	s.mountID = entry.ID
	return s, nil
}

// mountStopped is why mount.cifs is not running any more.
func mountStopped(err error) string {
	if errors.Is(err, context.DeadlineExceeded) {
		return "mount.cifs did not finish in time and was killed"
	}
	return "mount.cifs was killed: the operation was cancelled"
}

// removeCredential unlinks the credentials file of the operation, and
// takes it as gone when nothing of the name is left.
func (s *Session) removeCredential() error {
	if !s.cred {
		return nil
	}
	if err := s.op.remove(credName); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	s.cred = false
	return nil
}

// cleanup takes down what the operation made. It has a budget of its own,
// from context.Background(): the context of the operation may have ended,
// and the mount must come down all the same. Every step leaves what it
// cannot take down cleanly, with the reason, and goes on with what does
// not depend on it.
func (s *Session) cleanup() *Failure {
	if s.base == nil {
		return nil
	}
	defer func() {
		for _, dir := range []bound{s.mpt, s.op, s.base} {
			if dir != nil {
				dir.close()
			}
		}
		s.mpt, s.op, s.base = nil, nil, nil
	}()
	if s.op == nil {
		return nil // the base directory was opened and nothing was made in it
	}
	var left []string
	var cause error // the first error underneath what stayed
	budget := false
	cctx, cancel := context.WithTimeout(context.Background(), s.opt.cleanupTimeout())
	defer cancel()
	spent := func() bool {
		if budget || cctx.Err() != nil {
			budget = true
			return true
		}
		return false
	}
	keep := func(path, why string) { left = append(left, path+": kept, "+why) }
	because := func(err error) {
		if cause == nil {
			cause = err
		}
	}
	done := func() *Failure {
		if len(left) == 0 {
			return nil
		}
		kind, reason := KindHost, "the temporary mount or its directories stay on the host"
		if budget {
			kind, reason = KindTimeout, "the cleanup did not finish within its timeout"
			because(cctx.Err())
		}
		return &Failure{Kind: kind, Reason: reason, Err: cause, Left: left}
	}

	// The credentials file goes first: it is the secret, and it is gone
	// before anything that may take time.
	if err := s.removeCredential(); err != nil {
		because(err)
		left = append(left, s.credPath+": kept, the credentials file cannot be removed: "+err.Error())
	}

	// The mount: only the one the operation made, and nothing takes it
	// down but umount(2).
	if s.ran {
		mounts, err := s.sys.readMounts(s.opt.MountInfo)
		if err != nil {
			because(err)
			keep(s.point, "the mount table cannot be read: "+err.Error())
			keep(s.opPath, "it holds the mount point")
			return done()
		}
		own, reason := ownMount(mounts, s.point, s.unc, s.mountID)
		switch {
		case reason != "":
			keep(s.point, reason)
			keep(s.opPath, "it holds the mount point")
			return done()
		case own != nil:
			if spent() {
				keep(s.point, "the cleanup budget was spent")
				keep(s.opPath, "it holds the mount point")
				return done()
			}
			// An open descriptor would keep the mount busy.
			s.mpt.close()
			if err := s.sys.unmount(s.point); err != nil {
				because(err)
				keep(s.point, unmountReason(err))
				keep(s.opPath, "it holds the mount point")
				return done()
			}
			if mounts, err = s.sys.readMounts(s.opt.MountInfo); err != nil {
				because(err)
				keep(s.point, "unmounted, but the mount table cannot be read: "+err.Error())
				keep(s.opPath, "it holds the mount point")
				return done()
			}
			if still := at(mounts, s.point); len(still) != 0 {
				keep(s.point, fmt.Sprintf("it is still a mount point of %s after the unmount", still[0].Source))
				keep(s.opPath, "it holds the mount point")
				return done()
			}
		}
	}

	// The mount point: the directory the operation made, plain and empty.
	if spent() {
		keep(s.point, "the cleanup budget was spent")
		keep(s.opPath, "the cleanup budget was spent")
		return done()
	}
	if mpt, err := s.op.directory(mountPointName); err != nil {
		because(err)
		keep(s.point, "it cannot be opened: "+err.Error())
	} else {
		id, idErr := mpt.identity()
		device, devErr := mpt.device()
		names, namesErr := mpt.entries()
		mpt.close()
		switch {
		case idErr != nil || devErr != nil || namesErr != nil:
			because(firstError(idErr, devErr, namesErr))
			keep(s.point, "it cannot be inspected: "+firstError(idErr, devErr, namesErr).Error())
		case id != s.mptID:
			keep(s.point, "it is no longer the directory the operation made")
		case device != s.mptDev:
			keep(s.point, "it is not a plain directory of the host: it shows device "+device)
		case len(names) != 0:
			keep(s.point, "it is not empty: "+strings.Join(names, ", "))
		default:
			if err := s.op.removeDirectory(mountPointName); err != nil {
				because(err)
				keep(s.point, "it cannot be removed: "+err.Error())
			}
		}
	}

	// The directory of the operation: the one the operation made, and empty.
	op, err := s.base.directory(s.opName)
	if err != nil {
		because(err)
		keep(s.opPath, "it cannot be opened: "+err.Error())
		return done()
	}
	id, idErr := op.identity()
	names, namesErr := op.entries()
	op.close()
	switch {
	case idErr != nil || namesErr != nil:
		because(firstError(idErr, namesErr, nil))
		keep(s.opPath, "it cannot be inspected: "+firstError(idErr, namesErr, nil).Error())
	case id != s.opID:
		keep(s.opPath, "it is no longer the directory the operation made")
	case len(names) != 0:
		keep(s.opPath, "it is not empty: "+strings.Join(names, ", "))
	default:
		s.op.close()
		if err := s.base.removeDirectory(s.opName); err != nil {
			because(err)
			keep(s.opPath, "it cannot be removed: "+err.Error())
		}
	}
	return done()
}

// unmountReason is why a mount stayed.
func unmountReason(err error) string {
	if errors.Is(err, errMountBusy) {
		return "the mount is busy: a process still uses it"
	}
	return "it cannot be unmounted: " + err.Error()
}

// firstError is the first of the errors that is not nil.
func firstError(errs ...error) error {
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	return errors.New("unknown error")
}

// operationName is the name of the directory of one operation: random, so
// that no operation can be given the directory of another.
func operationName() (string, error) {
	var bytes [operationRandom]byte
	if _, err := rand.Read(bytes[:]); err != nil {
		return "", fmt.Errorf("cannot draw the name of the directory of the operation: %w", err)
	}
	return operationPrefix + hex.EncodeToString(bytes[:]), nil
}
