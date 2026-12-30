// Package target checks whether a directory is a safe root for a backup
// copy and prepares the directory of a new job.
//
// Check is read-only and preliminary: it reads the host once, holds no
// locks and writes nothing, so the host can change right after it returns.
// Prepare is the only operation that changes something: after the live
// checks, and once more right before the change, it makes exactly one
// directory and removes nothing.
package target

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"slices"
	"strings"

	"github.com/drdevilster-wq/backuppanelGO/internal/disks"
)

var ErrPBSConflict = errors.New("destination conflicts with PBS storage")
var ErrPBSPreflight = fmt.Errorf("before transfer: %w", ErrPBSConflict)

var ErrUnmounted = errors.New("destination disk is not mounted")

// Host sources that Check reads.
const (
	MountInfoPath = "/proc/self/mountinfo"
	PBSConfigPath = "/etc/proxmox-backup/datastore.cfg"
)

// Request is what Check has to know about the job.
type Request struct {
	Path      string   // target root, strictly /mnt/<disk>/<target>
	UUID      string   // UUID of the ext4 filesystem the job was saved with
	OtherJobs []string // target roots of all the other jobs, without this one
}

// Report is the verdict of Check.
type Report struct {
	pbsConflict bool
	Safe        bool     `json:"safe"`
	Reasons     []string `json:"reasons,omitempty"` // why nothing may be written to the target
}

// Check reports whether req.Path may become the root of a backup copy.
//
// A nil error means the check was completed and Report.Safe is the verdict.
// An error means it could not be completed — the disks are unknown, or the
// PBS configuration is absent, unreadable or invalid — and the target has to
// be treated as unsafe as well. The check is preliminary: before writing, the
// executor has to repeat it, because nothing is locked meanwhile.
func Check(ctx context.Context, req Request) (Report, error) {
	if req.UUID == "" {
		return Report{}, errors.New("target: the UUID of the target disk is required")
	}
	listed, err := disks.List(ctx)
	if err != nil {
		return Report{}, fmt.Errorf("target: %w", err)
	}
	return check(req, sources{
		disks: listed, fs: osFS{}, deviceID: deviceID, stat: statDevice,
		mountInfoPath: MountInfoPath, pbsConfigPath: PBSConfigPath,
	})
}

// check is Check with every host source injectable for tests.
func check(req Request, src sources) (Report, error) {
	mounts, err := readMounts(src.mountInfoPath)
	if err != nil {
		return Report{}, err
	}
	datastores, err := readDatastores(src.pbsConfigPath)
	if err != nil {
		return Report{}, err
	}
	src.mounts, src.datastores = mounts, datastores
	return evaluate(req, src)
}

// sources is the host state that evaluate works on.
type sources struct {
	disks         disks.Result
	mounts        []mountInfo
	datastores    []pbsDatastore
	fs            fileSystem
	deviceID      func(partition string) (string, error) // "major:minor" of the device node
	stat          func(name string) (devID, error)       // device of the directory itself, links not followed
	mountInfoPath string
	pbsConfigPath string
}

// fileSystem is the read-only view of the directory tree that the check needs.
type fileSystem interface {
	Lstat(name string) (entry, error)
	Entries(name string) ([]string, error)
}

// entry tells a directory from everything else, symbolic links included.
type entry interface {
	IsDir() bool
	IsSymlink() bool
}

// evaluate applies every rule of ARCHITECTURE.md section 5 that needs no write.
func evaluate(req Request, src sources) (Report, error) {
	disk, _, ok := splitTarget(req.Path)
	if !ok {
		return blocked(fmt.Sprintf("%q is not a strict /mnt/<disk>/<target> path", req.Path)), nil
	}
	mountPoint := "/mnt/" + disk

	found, reason := diskByUUID(req, src)
	if reason != "" {
		return blocked(reason), nil
	}
	if found.MountPoint == nil || *found.MountPoint != mountPoint {
		where := "it is not mounted"
		if found.MountPoint != nil {
			where = "it is mounted at " + *found.MountPoint
		}
		return blocked(fmt.Sprintf("disk %s with UUID %s is not mounted at %s: %s",
			found.Partition, req.UUID, mountPoint, where)), nil
	}

	exists, reason, err := inspectComponents(src, req.Path, mountPoint)
	if err != nil {
		return Report{}, err
	}
	if reason != "" {
		return blocked(reason), nil
	}

	mount, reason := findMount(src, mountPoint)
	if reason != "" {
		return blocked(reason), nil
	}

	device, err := src.deviceID(found.Partition)
	if err != nil {
		return Report{}, fmt.Errorf("target: %w", err)
	}
	if device != mount.Device {
		return blocked(fmt.Sprintf("%s is device %s, but %s is device %s",
			found.Partition, device, mountPoint, mount.Device)), nil
	}
	visible, err := src.stat(mountPoint)
	if err != nil {
		return Report{}, fmt.Errorf("target: cannot inspect %s: %w", mountPoint, err)
	}
	// The device of the directory the process really sees must be the device
	// of the mount: a filesystem mounted over /mnt afterwards hides the disk,
	// while mountinfo keeps listing it.
	if visible.String() != mount.Device {
		return blocked(fmt.Sprintf(
			"%s looks hidden: the visible directory is on device %s, the mounted filesystem on %s",
			mountPoint, visible, mount.Device)), nil
	}

	reasons, pbs, err := policyReasons(req, src, mountPoint, exists)
	if err != nil {
		return Report{}, err
	}
	if len(reasons) > 0 {
		return Report{Reasons: reasons, pbsConflict: pbs}, nil
	}
	return Report{Safe: true}, nil
}

func blocked(reasons ...string) Report {
	return Report{Reasons: reasons}
}

// splitTarget breaks a strict /mnt/<disk>/<target> path into its parts.
// Relative paths, empty, "." and ".." components, trailing slashes and
// control characters are not accepted: nothing may step outside the target.
func splitTarget(target string) (disk, name string, ok bool) {
	if !isStrictPath(target) || !strings.HasPrefix(target, "/mnt/") {
		return "", "", false
	}
	parts := strings.Split(target, "/") // "", "mnt", disk, target
	if len(parts) != 4 {
		return "", "", false
	}
	return parts[2], parts[3], true
}

// diskByUUID finds the disk the job was saved with among the available ones.
// System disks and disks mounted outside /mnt/<name> are not among them.
func diskByUUID(req Request, src sources) (*disks.Disk, string) {
	for _, conflict := range src.disks.Conflicts {
		if strings.EqualFold(conflict.UUID, req.UUID) {
			return nil, fmt.Sprintf("UUID %s is carried by %s: the disk cannot be identified",
				req.UUID, strings.Join(conflict.Partitions, ", "))
		}
	}
	for i := range src.disks.Disks {
		if strings.EqualFold(src.disks.Disks[i].UUID, req.UUID) {
			return &src.disks.Disks[i], ""
		}
	}
	return nil, fmt.Sprintf("no available disk has UUID %s: it is missing, a system disk or mounted outside /mnt/<name>",
		req.UUID)
}

// inspectComponents rejects symbolic links and non-directories on the way to
// the target. The target itself may still be missing: the job creates it.
func inspectComponents(src sources, target, mountPoint string) (exists bool, reason string, err error) {
	for _, component := range []string{"/mnt", mountPoint, target} {
		info, statErr := src.fs.Lstat(component)
		switch {
		case statErr == nil:
		case errors.Is(statErr, fs.ErrNotExist) && component == target:
			return false, "", nil
		default:
			return false, "", fmt.Errorf("target: cannot inspect %s: %w", component, statErr)
		}
		switch {
		case info.IsSymlink():
			return false, component + " is a symbolic link", nil
		case !info.IsDir():
			return false, component + " is not a directory", nil
		}
	}
	return true, "", nil
}

// findMount returns the one ext4 filesystem mounted at mountPoint and the
// reason why it is not acceptable, or "" when everything is fine.
func findMount(src sources, mountPoint string) (*mountInfo, string) {
	var found *mountInfo
	count := 0
	for i := range src.mounts {
		if src.mounts[i].Point == mountPoint {
			found, count = &src.mounts[i], count+1
		}
	}
	switch {
	case count == 0:
		return nil, fmt.Sprintf("%s is not a mount point: a copy would land on the system filesystem", mountPoint)
	case count > 1:
		return nil, fmt.Sprintf("%d filesystems are mounted at %s", count, mountPoint)
	case found.FSType != "ext4":
		return nil, fmt.Sprintf("%s is mounted as %s, not as ext4", mountPoint, found.FSType)
	case found.Root != "/":
		return nil, fmt.Sprintf("%s is a bind mount of %s of its device", mountPoint, found.Root)
	}
	for i := range src.mounts {
		other := &src.mounts[i]
		switch {
		case other.ID == found.ID:
		case other.Device == found.Device:
			return nil, fmt.Sprintf("the device of %s is also mounted at %s: a bind mount", mountPoint, other.Point)
		case strings.HasPrefix(other.Point, mountPoint+"/"):
			return nil, fmt.Sprintf("%s is mounted inside %s", other.Point, mountPoint)
		}
	}
	return found, ""
}

// policyReasons matches the target against the other jobs, the PBS datastores
// and the entries of the target directory and of the root of the disk. Every
// rule is applied; the reasons are returned together.
func policyReasons(req Request, src sources, mountPoint string, exists bool) ([]string, bool, error) {
	var reasons []string
	for _, job := range req.OtherJobs {
		if !isStrictPath(job) {
			reasons = append(reasons, fmt.Sprintf("the path %q of another job is not a strict path", job))
			continue
		}
		reason, err := inspectProtected(src, job)
		if err != nil {
			return nil, false, err
		}
		if reason != "" {
			reasons = append(reasons, fmt.Sprintf("the path %s of another job %s", job, reason))
			continue
		}
		if intersects(req.Path, job) {
			reasons = append(reasons, fmt.Sprintf("the target intersects the path %s of another job", job))
		}
	}
	otherReasons := len(reasons)
	for _, store := range src.datastores {
		if !isStrictPath(store.Path) {
			return nil, false, fmt.Errorf("the path %q of the PBS datastore %q is not a strict path", store.Path, store.Name)
		}
		reason, err := inspectProtected(src, store.Path)
		if err != nil {
			return nil, false, err
		}
		if reason != "" {
			reasons = append(reasons, fmt.Sprintf("the path %s of the PBS datastore %q %s", store.Path, store.Name, reason))
			continue
		}
		if intersects(req.Path, store.Path) {
			reasons = append(reasons, fmt.Sprintf(
				"the target intersects the PBS datastore %q at %s: manual check and another target are required",
				store.Name, store.Path))
		}
	}

	signs, err := datastoreSigns(src, mountPoint)
	if err != nil {
		return nil, false, err
	}
	reasons = append(reasons, signReasons("the root of the disk "+mountPoint, signs)...)
	if exists {
		signs, err = datastoreSigns(src, req.Path)
		if err != nil {
			return nil, false, err
		}
		reasons = append(reasons, signReasons(req.Path, signs)...)
	}
	return reasons, len(reasons) > otherReasons, nil
}

// inspectProtected examines every component of a protected path from the
// root down. A missing component ends the check: what does not exist cannot
// lead anywhere. A symbolic link, a non-directory or a component that cannot
// be read is reported: such a path may point anywhere, including into the
// target.
func inspectProtected(src sources, protected string) (string, error) {
	components := strings.Split(protected, "/")
	for i := 2; i <= len(components); i++ {
		component := strings.Join(components[:i], "/")
		info, err := src.fs.Lstat(component)
		switch {
		case err == nil:
		case errors.Is(err, fs.ErrNotExist):
			return "", nil
		default:
			return "", fmt.Errorf("cannot inspect %s: %w", component, err)
		}
		if info.IsSymlink() {
			return "goes through a symbolic link: " + component, nil
		}
		if !info.IsDir() {
			return "goes through a non-directory: " + component, nil
		}
	}
	return "", nil
}

// datastoreSigns lists the entries of directory that point at a PBS datastore.
func datastoreSigns(src sources, directory string) (names []string, err error) {
	_, statErr := src.fs.Lstat(directory)
	if errors.Is(statErr, fs.ErrNotExist) {
		return nil, nil
	}
	if statErr != nil {
		return nil, fmt.Errorf("cannot inspect %s: %w", directory, statErr)
	}
	entries, err := src.fs.Entries(directory)
	if err != nil {
		return nil, fmt.Errorf("cannot read %s: %w", directory, err)
	}
	for _, name := range entries {
		if isDatastoreSign(name) {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return names, nil
}

// signReasons names the datastore signs found in what.
func signReasons(what string, signs []string) []string {
	if len(signs) == 0 {
		return nil
	}
	if slices.Contains(signs, ".chunks") {
		return []string{fmt.Sprintf("%s contains %s: it is a PBS datastore", what, strings.Join(signs, ", "))}
	}
	return []string{fmt.Sprintf(
		"%s contains %s: it may be a PBS datastore, manual check required", what, strings.Join(signs, ", "))}
}

// isStrictPath reports whether text is an absolute path without ".", "..",
// empty components, trailing slash or control characters: nothing may step
// outside it whatever the directories are.
func isStrictPath(text string) bool {
	if !strings.HasPrefix(text, "/") || path.Clean(text) != text {
		return false
	}
	return strings.IndexFunc(text, func(r rune) bool { return r < 0x20 || r == 0x7f }) < 0
}

// intersects reports whether both paths are equal or one lies inside the
// other. Paths are compared by component: git and git-old do not intersect.
func intersects(a, b string) bool {
	return isUnder(a, b) || isUnder(b, a)
}

// isUnder reports whether child is parent itself or lies below it. Both must
// be strict absolute paths. Every absolute path lies below "/".
func isUnder(child, parent string) bool {
	return child == parent || parent == "/" || strings.HasPrefix(child, parent+"/")
}

// osFS reads the real directory tree without following symbolic links.
type osFS struct{}

func (osFS) Lstat(name string) (entry, error) {
	info, err := os.Lstat(name)
	return osEntry{info}, err
}

func (osFS) Entries(name string) ([]string, error) {
	items, err := os.ReadDir(name)
	if err != nil {
		return nil, err
	}
	names := make([]string, len(items))
	for i, item := range items {
		names[i] = item.Name()
	}
	return names, nil
}

type osEntry struct{ info fs.FileInfo }

func (e osEntry) IsDir() bool     { return e.info.IsDir() }
func (e osEntry) IsSymlink() bool { return e.info.Mode()&fs.ModeSymlink != 0 }

var _ fileSystem = osFS{}
