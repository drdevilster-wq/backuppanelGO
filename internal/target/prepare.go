package target

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"strings"
	"sync"
	"syscall"
)

// Mode is how the root directory of a backup copy comes to be for a new
// job. The ways are kept apart on purpose: a job that makes a directory
// never adopts one that is already there, and a job that selects one never
// makes it.
type Mode string

const (
	// ModeCreateNew is a manual job whose directory the panel makes. The
	// target must not exist; a directory that appeared meanwhile is never
	// adopted.
	ModeCreateNew Mode = "create-new"
	// ModeSelectExisting is a manual job that uses a directory that exists.
	// An empty one is taken as it is; a non-empty one needs the explicit
	// confirmation of the mirroring risk. Nothing is ever made, and a
	// directory that is gone is refused.
	ModeSelectExisting Mode = "select-existing"
	// ModeScheduledNew is a job by schedule: the panel makes a new empty
	// directory. Anything existing, empty or not, is refused whatever the
	// confirmation says.
	ModeScheduledNew Mode = "scheduled-new"
)

// known reports whether m is one of the three modes.
func (m Mode) known() bool {
	switch m {
	case ModeCreateNew, ModeSelectExisting, ModeScheduledNew:
		return true
	}
	return false
}

// Status is the outcome of Prepare.
type Status string

const (
	// StatusCreated: a new directory was made and is ready for the copy.
	StatusCreated Status = "created"
	// StatusSelected: an existing directory was taken and is ready.
	StatusSelected Status = "selected"
	// StatusConfirmation: the directory is not empty and the mirroring risk
	// was not confirmed. Nothing was changed; call again with
	// PrepareRequest.ConfirmMirrorRisk once it is.
	StatusConfirmation Status = "confirmation"
	// StatusRefused: the rules forbid the target. Nothing was made.
	StatusRefused Status = "refused"
	// StatusFailed: the directory was made or taken, but it is not ready.
	// Reasons say why, and whether a made directory is left in place.
	StatusFailed Status = "failed"
)

// PrepareRequest is what Prepare has to know about the new job.
type PrepareRequest struct {
	// Mode is how the directory comes to be; any other value is refused.
	Mode Mode
	// Path, UUID and OtherJobs as Check needs them: the target root, the
	// ext4 filesystem the job is saved with, and the target roots of all
	// the other jobs.
	Request
	// ConfirmMirrorRisk is the explicit confirmation of the risk of
	// mirroring into a non-empty directory: every file the source does not
	// have will be deleted from the target. It is consulted in
	// ModeSelectExisting only; in the other modes nothing existing is
	// accepted whatever it says.
	ConfirmMirrorRisk bool
}

// ListedEntries is how many names of a non-empty directory PrepareResult
// lists; the number of all of them is reported as well.
const ListedEntries = 10

// PrepareResult reports one preparation.
type PrepareResult struct {
	Status Status `json:"status"`
	Path   string `json:"path"`
	UUID   string `json:"uuid"`
	Device string `json:"device,omitempty"` // the partition of the disk
	// InFstab is informational only, from disks.List; no rule depends on it.
	InFstab *bool `json:"in_fstab"`
	// Created reports that Prepare made the directory. Once true it stays
	// true: the directory is left in place whatever happens next, because
	// Prepare removes nothing.
	Created bool `json:"created"`
	// Empty tells whether the directory holds no entry at all, hidden ones
	// included; nil when the directory was not looked into.
	Empty *bool `json:"empty"`
	// EntryCount is the number of entries in the directory, hidden ones
	// included; Entries lists the first of them.
	EntryCount int `json:"entry_count,omitempty"`
	// Entries are the first names of the directory in sorted order, hidden
	// ones included; omitted when there are none.
	Entries []string `json:"entries,omitempty"`
	// Probe is the write test made on the directory once it was there; nil
	// when the test was not run.
	Probe *ProbeWriteResult `json:"probe,omitempty"`
	// Reasons explain every status but created and selected.
	Reasons []string `json:"reasons,omitempty"`
}

// LeftBehindError reports a failure after the directory was made: the
// directory stays where it was made, because Prepare removes nothing.
type LeftBehindError struct {
	Path string // the directory that was made
	Err  error  // what went wrong after it
}

func (e *LeftBehindError) Error() string {
	return fmt.Sprintf("target: %s was made and is left in place, nothing is removed: %v", e.Path, e.Err)
}

func (e *LeftBehindError) Unwrap() error { return e.Err }

// prepareSerializer serializes Prepare inside the process: two preparations
// cannot both check the host and make a directory at the same time.
var prepareSerializer sync.Mutex

// Prepare makes or selects the root directory of a backup copy for a new
// job and proves that it is ready.
//
// The modes are kept apart on purpose:
//
//   - ModeCreateNew: the target must not exist. Prepare makes it. A
//     directory that appeared meanwhile is never adopted.
//   - ModeSelectExisting: the target must exist. Prepare makes nothing; one
//     that is gone is refused. An empty directory is taken as it is; a
//     non-empty one, hidden entries included, needs ConfirmMirrorRisk, and
//     without it the result is StatusConfirmation and nothing is written.
//   - ModeScheduledNew: like ModeCreateNew, and an existing directory is
//     refused whatever ConfirmMirrorRisk says.
//
// Any other mode is refused before the host is read.
//
// Before anything is changed the live checks of Check run: UUID, mount
// table, other jobs, PBS datastores and their signs, symbolic links. Right
// before the directory is made they run once more, the bound root of the
// disk must still be the checked directory on the device of the disk, and
// exactly one directory is made relative to that descriptor; EEXIST is a
// refusal. After the directory is there the checks run again and the write
// test of ProbeWrite runs on the bound directory, with its own guard
// against replacement before and after the write.
//
// A nil error means Prepare ran and PrepareResult.Status is the outcome:
// created, selected, confirmation, refused or failed. An error means
// Prepare could not be finished — the host could not be read, a system
// call failed, or the context was cancelled — and the target is not ready.
// Prepare removes nothing and changes no permission of anything existing:
// when the directory was made before an error, the error is a
// *LeftBehindError and PrepareResult.Created is true, and a failed verdict
// says in its reasons that the directory is left in place.
//
// Like Check, Prepare is a snapshot: the host may change right after it
// returns.
func Prepare(ctx context.Context, req PrepareRequest) (PrepareResult, error) {
	return prepareWith(ctx, req, hostPreparer())
}

// preparer is the operating-system layer of Prepare.
type preparer interface {
	// supported reports why Prepare cannot run here, or nil.
	supported() error
	// read collects the live host state the way Check reads it: the disks,
	// the mount table, the PBS configuration and the readers of the tree.
	read(ctx context.Context) (sources, error)
	// openParent binds the root of the disk: every component of its name
	// is opened without following a symbolic link, and the descriptor of
	// the last one is kept.
	openParent(mountPoint string) (prepareDirectory, error)
	// probe is the operating-system layer of the write test.
	probe() probeOS
}

// prepareDirectory is a directory bound to a descriptor, as the write test
// needs it, with what Prepare does through the descriptor of a parent.
type prepareDirectory interface {
	probeDirectory
	// entries lists every name in the directory, hidden ones included.
	entries() ([]string, error)
	// makeSubdirectory makes exactly one directory named name inside the
	// bound directory, relative to its descriptor: the name is looked up
	// in that directory alone, no symbolic link is followed, and a name
	// that is taken is EEXIST.
	makeSubdirectory(name string) error
	// openSubdirectory opens the directory named name inside the bound one
	// without following a symbolic link, and binds it.
	openSubdirectory(name string) (prepareDirectory, error)
}

// prepareWith is Prepare on a given operating-system layer.
func prepareWith(ctx context.Context, req PrepareRequest, sys preparer) (PrepareResult, error) {
	prepareSerializer.Lock()
	defer prepareSerializer.Unlock()
	if ctx == nil {
		return PrepareResult{}, errors.New("target: nil context")
	}
	if err := ctx.Err(); err != nil {
		return PrepareResult{}, err
	}
	if err := sys.supported(); err != nil {
		return PrepareResult{}, err
	}
	result := PrepareResult{Status: StatusRefused, Path: req.Path, UUID: req.UUID}

	// The rules that need no host come first, so that a request that cannot
	// be right is refused before anything is read.
	disk, name, ok := splitTarget(req.Path)
	switch {
	case !req.Mode.known():
		return refused(result, fmt.Sprintf("%q is not a known mode: %s, %s or %s",
			req.Mode, ModeCreateNew, ModeSelectExisting, ModeScheduledNew)), nil
	case !ok:
		return refused(result, fmt.Sprintf("%q is not a strict /mnt/<disk>/<target> path", req.Path)), nil
	case req.UUID == "":
		return refused(result, "the UUID of the target disk is required"), nil
	case isDatastoreSign(name):
		return refused(result, fmt.Sprintf(
			"%s may not be a target: %s in the root of the disk is a sign of a PBS datastore, and the whole disk would be excluded from the targets",
			req.Path, name)), nil
	}
	mountPoint := "/mnt/" + disk

	// Live checks before any change: every rule of Check on the host as it
	// is right now.
	src, err := sys.read(ctx)
	if err != nil {
		return result, fmt.Errorf("target: cannot read the host: %w", err)
	}
	report, err := evaluate(req.Request, src)
	if err != nil {
		return result, err
	}
	if !report.Safe {
		return refused(result, report.Reasons...), nil
	}
	found, _ := diskByUUID(req.Request, src)
	result.Device, result.InFstab = found.Partition, found.InFstab
	exists, reason, err := inspectComponents(src, req.Path, mountPoint)
	if err != nil {
		return result, err
	}
	if reason == "" {
		reason = existenceReason(req.Mode, req.Path, exists)
	}
	if reason != "" {
		return refused(result, reason), nil
	}
	expected, err := src.deviceID(found.Partition)
	if err != nil {
		return result, fmt.Errorf("target: %w", err)
	}

	// The root of the disk is bound to a descriptor that was opened
	// component by component without following a symbolic link. Everything
	// below goes through this descriptor, so the directory that was checked
	// is the one that is worked on, whatever the names are changed to
	// meanwhile. It must be the filesystem the job is saved with.
	parent, err := sys.openParent(mountPoint)
	if err != nil {
		return result, fmt.Errorf("target: cannot open %s: %w", mountPoint, err)
	}
	defer parent.close()
	if reason, err := deviceReason(parent, mountPoint, req.UUID, expected); err != nil {
		return result, fmt.Errorf("target: cannot identify %s: %w", mountPoint, err)
	} else if reason != "" {
		return refused(result, reason), nil
	}

	var dir prepareDirectory
	if req.Mode == ModeSelectExisting {
		// The existing directory is opened through the parent without
		// following a symbolic link. One that is gone is not made.
		dir, err = parent.openSubdirectory(name)
		if reason := goneReason(req.Path, err); reason != "" {
			return refused(result, reason), nil
		}
		if err != nil {
			return result, fmt.Errorf("target: cannot open %s: %w", req.Path, err)
		}
		defer dir.close()
	} else {
		// Right before the change the host is read and checked once more in
		// full, and the bound root must still be the directory at its name.
		if src, err = sys.read(ctx); err != nil {
			return result, fmt.Errorf("target: the host cannot be read right before the directory is made: %w", err)
		}
		if report, err = evaluate(req.Request, src); err != nil {
			return result, err
		}
		if !report.Safe {
			return refused(result, "the host changed before the directory could be made: "+
				strings.Join(report.Reasons, "; ")), nil
		}
		found, _ = diskByUUID(req.Request, src)
		if expected, err = src.deviceID(found.Partition); err != nil {
			return result, fmt.Errorf("target: %w", err)
		}
		exists, reason, err := inspectComponents(src, req.Path, mountPoint)
		if err != nil {
			return result, err
		}
		if reason == "" {
			reason = existenceReason(req.Mode, req.Path, exists)
		}
		if reason != "" {
			return refused(result, "the host changed before the directory could be made: "+reason), nil
		}
		if reason, err := deviceReason(parent, mountPoint, req.UUID, expected); err != nil {
			return result, fmt.Errorf("target: cannot identify %s: %w", mountPoint, err)
		} else if reason != "" {
			return refused(result, "the host changed before the directory could be made: "+reason), nil
		}
		gone, err := replaced(parent, mountPoint)
		if err != nil {
			return result, fmt.Errorf("target: cannot re-check %s before the directory is made: %w", mountPoint, err)
		}
		if gone {
			return refused(result, fmt.Sprintf("%s is no longer the directory that was checked: it was replaced before %s could be made",
				mountPoint, req.Path)), nil
		}
		if err := ctx.Err(); err != nil {
			return result, err
		}

		// The one and only change: a single directory, made relative to
		// the bound root. A name that is taken is never adopted.
		if err := parent.makeSubdirectory(name); err != nil {
			if errors.Is(err, fs.ErrExist) {
				return refused(result, fmt.Sprintf(
					"%s appeared before it could be made: a directory that is already there is never adopted in the mode %s",
					req.Path, req.Mode)), nil
			}
			return refused(result, fmt.Sprintf("cannot make %s: %v", req.Path, err)), nil
		}
		result.Created, result.Status = true, StatusFailed
		gone, err = replaced(parent, mountPoint)
		if err != nil {
			return result, &LeftBehindError{Path: req.Path, Err: fmt.Errorf("cannot re-check %s after the directory was made: %w", mountPoint, err)}
		}
		if gone {
			return lateFailure(result, req.Path, fmt.Sprintf(
				"%s is no longer the directory that was checked: it was replaced while %s was made", mountPoint, req.Path)), nil
		}
		dir, err = parent.openSubdirectory(name)
		if err != nil {
			return result, &LeftBehindError{Path: req.Path, Err: fmt.Errorf("cannot open the directory that was made: %w", err)}
		}
		defer dir.close()
		if err := ctx.Err(); err != nil {
			return result, &LeftBehindError{Path: req.Path, Err: err}
		}
	}
	// The directory is there, made or taken: from here on every outcome
	// but success is a failure.
	result.Status = StatusFailed
	verb := "taken"
	if result.Created {
		verb = "made"
	}

	// The name must still lead to the directory that was bound.
	gone, err := replaced(dir, req.Path)
	if err != nil {
		return result, lateError(result, req.Path, fmt.Errorf("cannot re-check %s after it was %s: %w", req.Path, verb, err))
	}
	if gone {
		return lateFailure(result, req.Path, fmt.Sprintf(
			"%s is no longer the directory that was %s: it was replaced", req.Path, verb)), nil
	}

	// What the directory holds decides whether the risk of mirroring must be
	// confirmed. Every entry counts, hidden ones included; a few are named.
	names, err := dir.entries()
	if err != nil {
		return result, lateError(result, req.Path, fmt.Errorf("cannot read %s after it was %s: %w", req.Path, verb, err))
	}
	slices.Sort(names)
	initialNames := names
	count := len(names)
	if count > ListedEntries {
		names = names[:ListedEntries]
	}
	empty := count == 0
	result.Empty, result.Entries, result.EntryCount = &empty, names, count
	switch {
	case result.Created && !empty:
		return lateFailure(result, req.Path, fmt.Sprintf("%s is not empty after it was made: %s",
			req.Path, describeEntries(names, count))), nil
	case !result.Created && !empty && !req.ConfirmMirrorRisk:
		result.Status = StatusConfirmation
		result.Reasons = []string{fmt.Sprintf(
			"%s is not empty: %s. Mirroring deletes from the target every file the source does not have; the risk must be confirmed explicitly",
			req.Path, describeEntries(names, count))}
		return result, nil
	}

	// The directory is there: the host is checked once more in full, and
	// the write test runs on the bound directory itself; it has its own
	// guard against replacement before and after the write.
	if src, err = sys.read(ctx); err != nil {
		return result, lateError(result, req.Path, fmt.Errorf("the host cannot be read after the directory was %s: %w", verb, err))
	}
	if report, err = evaluate(req.Request, src); err != nil {
		return result, lateError(result, req.Path, fmt.Errorf("the host cannot be checked after the directory was %s: %w", verb, err))
	}
	if !report.Safe {
		return lateFailure(result, req.Path, append([]string{"the target is not safe any more:"}, report.Reasons...)...), nil
	}
	if err := ctx.Err(); err != nil {
		return result, lateError(result, req.Path, err)
	}
	// Reported as last seen; informational only.
	found, _ = diskByUUID(req.Request, src)
	result.Device, result.InFstab = found.Partition, found.InFstab
	probe, err := probeWrite(req.Request, sys.probe(), dir, src)
	if err != nil {
		return result, lateError(result, req.Path, fmt.Errorf("the write test could not be finished: %w", err))
	}
	result.Probe = &probe
	if !probe.OK {
		return lateFailure(result, req.Path, probe.Reasons...), nil
	}
	// A successful write probe does not imply the directory stayed empty.
	// Compare all names, including those omitted from the preview.
	if err := ctx.Err(); err != nil {
		return result, lateError(result, req.Path, err)
	}
	final, err := dir.entries()
	if err != nil {
		return result, lateError(result, req.Path, fmt.Errorf("cannot re-read %s: %w", req.Path, err))
	}
	slices.Sort(final)
	if !slices.Equal(initialNames, final) {
		empty = len(final) == 0
		result.EntryCount = len(final)
		result.Entries = final[:min(len(final), ListedEntries)]
		return lateFailure(result, req.Path, "directory contents changed during preparation; check the target again"), nil
	}
	if result.Created {
		result.Status = StatusCreated
	} else {
		result.Status = StatusSelected
	}
	return result, nil
}

// refused is the result of a request that the rules forbid.
func refused(result PrepareResult, reasons ...string) PrepareResult {
	result.Status = StatusRefused
	result.Reasons = append(result.Reasons, reasons...)
	return result
}

// lateFailure is the result of a refusal after the directory was made or
// taken. A directory that was made is named as left in place: Prepare
// removes nothing.
func lateFailure(result PrepareResult, path string, reasons ...string) PrepareResult {
	if result.Created {
		reasons = append(reasons, fmt.Sprintf("%s was made by this call and is left in place; nothing is removed", path))
	}
	result.Status = StatusFailed
	result.Reasons = append(result.Reasons, reasons...)
	return result
}

// lateError reports a failure after the directory was made or taken. When
// it was made, the error says that it is left in place.
func lateError(result PrepareResult, path string, err error) error {
	if result.Created {
		return &LeftBehindError{Path: path, Err: err}
	}
	return fmt.Errorf("target: %w", err)
}

// describeEntries names the entries of a non-empty directory: all of them
// when there are few, the count and the first ones when there are many.
func describeEntries(names []string, count int) string {
	if count <= len(names) {
		return strings.Join(names, ", ")
	}
	return fmt.Sprintf("%d entries, the first ones being %s", count, strings.Join(names, ", "))
}

// existenceReason reports why a target that exists, or is missing, does not
// go with the mode.
func existenceReason(mode Mode, target string, exists bool) string {
	switch mode {
	case ModeSelectExisting:
		if !exists {
			return fmt.Sprintf("%s does not exist: the mode %s takes a directory that is there and makes nothing when it is missing",
				target, mode)
		}
	case ModeCreateNew:
		if exists {
			return fmt.Sprintf("%s already exists: the mode %s makes a new directory and never adopts one that is there", target, mode)
		}
	case ModeScheduledNew:
		if exists {
			return fmt.Sprintf(
				"%s already exists: a job by schedule gets a new empty directory, and an existing one, empty or not, is refused whatever is confirmed",
				target)
		}
	}
	return ""
}

// goneReason reports why the target could not be opened as the existing
// directory when that is a verdict and not a failure: it is a symbolic link
// or not a directory any more, or it is gone.
func goneReason(target string, err error) string {
	switch {
	case err == nil:
		return ""
	case errors.Is(err, syscall.ELOOP), errors.Is(err, syscall.ENOTDIR):
		return fmt.Sprintf("%s is a symbolic link or not a directory any more: it was a directory at the check", target)
	case errors.Is(err, fs.ErrNotExist):
		return fmt.Sprintf("%s is gone: it was there at the check, and the mode %s makes nothing", target, ModeSelectExisting)
	}
	return ""
}

// deviceReason reports why the bound directory is not on the device of the
// disk with the UUID.
func deviceReason(dir prepareDirectory, name, uuid, device string) (string, error) {
	identity, _, err := dir.identity()
	if err != nil {
		return "", err
	}
	if identity.String() != device {
		return fmt.Sprintf("%s is on device %s, the disk with UUID %s is device %s", name, identity, uuid, device), nil
	}
	return "", nil
}

// replaced re-checks that name still leads to the bound directory itself,
// component by component without following a symbolic link; the error is
// the one of the re-check, the caller says when it was made.
func replaced(dir prepareDirectory, name string) (bool, error) {
	same, err := dir.stillName(name)
	return !same, err
}

// isDatastoreSign reports whether an entry with this name points at a PBS
// datastore: see datastoreSigns.
func isDatastoreSign(name string) bool {
	switch name {
	case ".chunks", "ns", "vm", "ct":
		return true
	}
	return false
}
