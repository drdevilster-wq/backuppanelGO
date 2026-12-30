// Package mount mounts and unmounts one non-system ext4 disk at /mnt/<name>
// on behalf of an administrator.
//
// The operations are deliberate and narrow: the disk is identified by the
// UUID the caller expects, the mount point is a directory directly under
// /mnt, nothing is formatted, fstab entries are read-only, no directory is ever removed, and the directory under /mnt is
// kept after an unmount.
package mount

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"

	"github.com/drdevilster-wq/backuppanelGO/internal/disks"
	"github.com/drdevilster-wq/backuppanelGO/internal/target"
)

// ErrUnsupported is returned where the operations cannot be made safe.
var ErrUnsupported = errors.New("mount: mounting is available on Linux only")

// MountRequest is what Mount has to know.
type MountRequest struct {
	UUID string // the ext4 filesystem the administrator expects
	Name string // directory directly under /mnt, created when missing
	// ActivePaths are the target roots of the jobs that are active now:
	// running, queued, or holding a lock on their disk. They must not be
	// covered by the new mount. Idle jobs are not listed here. Each path
	// must be strict.
	ActivePaths []string
}

// Options are the paths of the host that the operations read and change.
type Options struct {
	Mnt       string // the directory the mount points live under, "/mnt"
	MountInfo string // "/proc/self/mountinfo"
	PBSConfig string // "/etc/proxmox-backup/datastore.cfg"
	DryRun    bool   // refuse right before any change: for tests
}

// Result reports one operation.
type Result struct {
	OK      bool     `json:"ok"`
	Action  string   `json:"action"` // "mount" or "unmount"
	UUID    string   `json:"uuid"`
	Device  string   `json:"device"`            // the partition, for example /dev/sdb1
	Mount   string   `json:"mount"`             // the mount point, /mnt/<name>
	Created bool     `json:"created"`           // the mount point was created by Mount
	InFstab *bool    `json:"in_fstab"`          // from disks.List
	Reasons []string `json:"reasons,omitempty"` // why nothing was changed
}

// DefaultOptions are the paths of the real host.
func DefaultOptions() Options {
	return Options{Mnt: "/mnt", MountInfo: target.MountInfoPath, PBSConfig: target.PBSConfigPath}
}

// MountFlags are the mount options of a backup disk as mount(2) takes them:
// nothing on it may raise privileges, be treated as a device, or be executed.
// They appear in the sixth field of mountinfo, not among the superblock options.
const MountFlags = "nosuid,nodev,noexec"

// serializer serializes the operations inside the process: one mount or
// unmount at a time, so that two of them cannot both act on the same state.
var serializer sync.Mutex

// Mount mounts the ext4 filesystem with the expected UUID at /mnt/<name>.
//
// A nil error means the operation ran and Result.OK is the outcome. An error
// means it could not be decided: the disks are unknown, the PBS
// configuration is absent or invalid, or the host could not be inspected.
// A directory that Mount created is kept in every case; nothing is removed.
func Mount(ctx context.Context, req MountRequest) (Result, error) {
	serializer.Lock()
	defer serializer.Unlock()
	return mountWith(ctx, req, DefaultOptions(), hostSystem())
}

func mountWith(ctx context.Context, req MountRequest, opt Options, sys system) (Result, error) {
	if ctx == nil {
		return Result{}, errors.New("mount: nil context")
	}
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	if err := sys.supported(); err != nil {
		return Result{}, err
	}
	result := Result{Action: "mount", UUID: req.UUID}
	if req.UUID == "" {
		return refused(result, "the expected UUID of the disk is required"), nil
	}
	if !isMountName(req.Name) {
		return refused(result, fmt.Sprintf(
			"%q is not a valid mount point name: letters, digits, -, _ and . are allowed, the name may not start with a dot", req.Name)), nil
	}
	for _, path := range req.ActivePaths {
		if !target.IsStrictPath(path) {
			return refused(result, fmt.Sprintf("the active path %q is not a strict path", path)), nil
		}
	}
	mountPoint := opt.Mnt + "/" + req.Name

	// Fresh state, every time: the disk, the mount table, the PBS paths.
	listed, err := sys.listDisks(ctx)
	if err != nil {
		return Result{}, fmt.Errorf("mount: %w", err)
	}
	state, err := sys.readState(opt.MountInfo, opt.PBSConfig)
	if err != nil {
		return Result{}, fmt.Errorf("mount: %w", err)
	}
	plan, result := planMount(req, mountPoint, listed, state)
	if !plan.allowed {
		return result, nil
	}
	// The paths that must stay uncovered must be real directories of real
	// parents: a symbolic link in any of them may point into the new mount.
	if reason, err := protectedPathsClear(sys, state.Datastores, req.ActivePaths); err != nil {
		return Result{}, fmt.Errorf("mount: %w", err)
	} else if reason != "" {
		return refused(result, reason), nil
	}

	// /mnt itself must be a real directory.
	kind, err := sys.inspect(opt.Mnt)
	if err != nil {
		return Result{}, fmt.Errorf("mount: cannot inspect %s: %w", opt.Mnt, err)
	}
	if kind != "dir" {
		return refused(result, fmt.Sprintf("%s is a symbolic link or not a directory", opt.Mnt)), nil
	}

	// The mount point is an existing empty directory, or exactly one
	// directory is created for it.
	kind, err = sys.inspect(mountPoint)
	if err != nil {
		return Result{}, fmt.Errorf("mount: cannot inspect %s: %w", mountPoint, err)
	}
	created := false
	switch kind {
	case "":
		if opt.DryRun {
			return refused(result, "dry run: the mount point does not exist and would be created"), nil
		}
		if err := sys.makeDirectory(opt.Mnt, req.Name); err != nil {
			return refused(result, fmt.Sprintf("cannot create %s: %v", mountPoint, err)), nil
		}
		created = true
	case "dir":
	default:
		return refused(result, fmt.Sprintf("%s is a symbolic link or not a directory", mountPoint)), nil
	}

	// The plan is made again on the state as it is now, right before the
	// change; a directory that was created stays whatever comes next.
	if listed, err = sys.listDisks(ctx); err != nil {
		return Result{}, fmt.Errorf("mount: %w", err)
	}
	if state, err = sys.readState(opt.MountInfo, opt.PBSConfig); err != nil {
		return Result{}, fmt.Errorf("mount: %w", err)
	}
	if plan, result = planMount(req, mountPoint, listed, state); !plan.allowed {
		return result, nil
	}
	if reason, err := protectedPathsClear(sys, state.Datastores, req.ActivePaths); err != nil {
		return Result{}, fmt.Errorf("mount: %w", err)
	} else if reason != "" {
		return refused(result, reason), nil
	}
	device, err := sys.device(plan.partition)
	if err != nil {
		return Result{}, fmt.Errorf("mount: %w", err)
	}

	// The mount point is bound to a descriptor opened without following a
	// symbolic link, and it must be empty right now.
	bound, err := sys.bind(mountPoint)
	if err != nil {
		return Result{}, fmt.Errorf("mount: cannot bind %s: %w", mountPoint, err)
	}
	defer bound.close()
	if names, err := bound.entries(); err != nil {
		return Result{}, fmt.Errorf("mount: cannot read %s: %w", mountPoint, err)
	} else if len(names) != 0 {
		return refused(result, fmt.Sprintf("%s is not empty: %s", mountPoint, strings.Join(names, ", "))), nil
	}
	if opt.DryRun {
		return refused(result, "dry run: nothing was changed"), nil
	}

	if err := sys.mount(plan.partition, bound, MountFlags); err != nil {
		return refused(result, fmt.Sprintf("mount failed: %v", err)), nil
	}

	// Verify: the mount table shows exactly the mount that was asked for,
	// and the disks are listed with the disk at the mount point.
	after, err := sys.readState(opt.MountInfo, opt.PBSConfig)
	if err != nil {
		return Result{}, fmt.Errorf("mount: mounted, but the result cannot be verified: %w", err)
	}
	if reason := verifyMounted(after, mountPoint, device); reason != "" {
		return refused(result, "mounted, but the verification failed: "+reason), nil
	}
	if listed, err = sys.listDisks(ctx); err != nil {
		return Result{}, fmt.Errorf("mount: mounted, but the disks cannot be verified: %w", err)
	}
	if reason := verifyListed(listed, req.UUID, plan.partition, mountPoint); reason != "" {
		return refused(result, "mounted, but the verification failed: "+reason), nil
	}
	result.OK, result.Created, result.Mount, result.InFstab = true, created, mountPoint, inFstab(listed, req.UUID)
	return result, nil
}

// mountPlan is what planMount decided.
type mountPlan struct {
	allowed   bool
	partition string // the device node to mount
}

// planMount applies every rule of the mount that needs no change.
func planMount(req MountRequest, mountPoint string, listed disks.Result, state target.State) (mountPlan, Result) {
	result := Result{Action: "mount", UUID: req.UUID}
	var disk *disks.Disk
	for i := range listed.Disks {
		if strings.EqualFold(listed.Disks[i].UUID, req.UUID) {
			if disk != nil {
				result.Reasons = []string{fmt.Sprintf("several available disks have UUID %s", req.UUID)}
				return mountPlan{}, result
			}
			disk = &listed.Disks[i]
		}
	}
	for _, conflict := range listed.Conflicts {
		if strings.EqualFold(conflict.UUID, req.UUID) {
			result.Reasons = []string{fmt.Sprintf("UUID %s is carried by %s: the disk cannot be identified",
				req.UUID, strings.Join(conflict.Partitions, ", "))}
			return mountPlan{}, result
		}
	}
	if disk == nil {
		result.Reasons = []string{fmt.Sprintf(
			"no available disk has UUID %s: it is missing, a system disk, mounted outside /mnt/<name> or not an ext4 disk with one partition", req.UUID)}
		return mountPlan{}, result
	}
	result.Device, result.InFstab = disk.Partition, disk.InFstab
	if disk.InFstab == nil || *disk.InFstab {
		return mountPlan{}, refused(result, "Управление недоступно: есть запись в fstab или файл не прочитан")
	}
	if disk.MountPoint != nil {
		result.Reasons = []string{fmt.Sprintf("%s is already mounted at %s", disk.Partition, *disk.MountPoint)}
		return mountPlan{}, result
	}
	if Reserved(listed, mountPoint) {
		return mountPlan{}, refused(result, "Точка занята в fstab")
	}
	if reason := mountPointFree(state, mountPoint, req.ActivePaths); reason != "" {
		result.Reasons = []string{reason}
		return mountPlan{}, result
	}
	return mountPlan{allowed: true, partition: disk.Partition}, result
}

// mountPointFree reports why nothing may be mounted at mountPoint: a mount
// there or above it, a PBS datastore, or an active path.
func mountPointFree(state target.State, mountPoint string, active []string) string {
	for _, m := range state.Mounts {
		switch {
		case m.Point == mountPoint:
			return fmt.Sprintf("%s is already a mount point of %s (%s)", mountPoint, m.Source, m.FSType)
		case m.Point != "/" && target.Intersects(mountPoint, m.Point):
			return fmt.Sprintf("%s lies inside the mounted %s", mountPoint, m.Point)
		}
	}
	for _, store := range state.Datastores {
		if target.Intersects(mountPoint, store.Path) {
			return fmt.Sprintf("%s intersects the PBS datastore %q at %s", mountPoint, store.Name, store.Path)
		}
	}
	for _, path := range active {
		if target.Intersects(mountPoint, path) {
			return fmt.Sprintf("%s intersects the active path %s", mountPoint, path)
		}
	}
	return ""
}

// protectedPathsClear walks every component of the PBS datastore paths and
// the active paths from the root down. A symbolic link or a non-directory
// among the existing components means the path may point anywhere, the new
// mount included: that is a refusal.
func protectedPathsClear(sys system, stores []target.Datastore, active []string) (string, error) {
	var paths []string
	for _, store := range stores {
		paths = append(paths, store.Path)
	}
	paths = append(paths, active...)
	for _, path := range paths {
		for component := path; ; component = strictParent(component) {
			kind, err := sys.inspect(component)
			if err != nil {
				return "", fmt.Errorf("cannot inspect %s: %w", component, err)
			}
			switch kind {
			case "":
				// Nothing below a missing component can exist either.
			case "dir", "mount":
			case "link":
				return fmt.Sprintf("%s goes through a symbolic link: %s", path, component), nil
			default:
				return fmt.Sprintf("%s goes through something that is not a directory: %s", path, component), nil
			}
			if component == "/" {
				break
			}
		}
	}
	return "", nil
}

// strictParent is path.Dir for a strict path without importing path: the
// text before the last slash, or "/" at the root.
func strictParent(path string) string {
	if at := strings.LastIndexByte(path, '/'); at > 0 {
		return path[:at]
	}
	return "/"
}

// verifyMounted reports why the mount table does not show the expected
// mount. The per-mount options (the sixth field of mountinfo) must carry
// every flag that was asked for; the superblock options are not consulted.
func verifyMounted(state target.State, mountPoint, device string) string {
	count := 0
	for _, m := range state.Mounts {
		if m.Point != mountPoint {
			continue
		}
		count++
		if m.Device != device || m.FSType != "ext4" || m.Root != "/" {
			return fmt.Sprintf("%s shows %s (%s, root %s) on device %s; expected ext4 with root / on device %s",
				mountPoint, m.Source, m.FSType, m.Root, m.Device, device)
		}
		for _, flag := range strings.Split(MountFlags, ",") {
			if !strings.Contains(","+m.Options+",", ","+flag+",") {
				return fmt.Sprintf("%s is mounted without %s", mountPoint, flag)
			}
		}
	}
	if count != 1 {
		return fmt.Sprintf("%d filesystems are mounted at %s, expected exactly one", count, mountPoint)
	}
	return ""
}

// verifyListed reports why the disks are not listed as the mount left them.
func verifyListed(listed disks.Result, uuid, partition, mountPoint string) string {
	for _, disk := range listed.Disks {
		if strings.EqualFold(disk.UUID, uuid) {
			if disk.Partition != partition {
				return fmt.Sprintf("%s is listed as %s after the mount", partition, disk.Partition)
			}
			if disk.MountPoint == nil || *disk.MountPoint != mountPoint {
				where := "not mounted"
				if disk.MountPoint != nil {
					where = "mounted at " + *disk.MountPoint
				}
				return fmt.Sprintf("%s is %s after the mount, expected %s", partition, where, mountPoint)
			}
			return ""
		}
	}
	return fmt.Sprintf("UUID %s is not listed after the mount", uuid)
}

// inFstab is the informational flag of the disk as listed.
func inFstab(listed disks.Result, uuid string) *bool {
	for _, disk := range listed.Disks {
		if strings.EqualFold(disk.UUID, uuid) {
			return disk.InFstab
		}
	}
	return nil
}

func refused(result Result, reasons ...string) Result {
	result.OK = false
	result.Reasons = append(result.Reasons, reasons...)
	return result
}

// isMountName reports whether name is a safe directory name under /mnt.
func isMountName(name string) bool {
	if name == "" || len(name) > 80 || name[0] == '.' || name == "-" {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '-', c == '_', c == '.':
		default:
			return false
		}
	}
	return name != "." && name != ".."
}

func Reserved(list disks.Result, point string) bool {
	for _, p := range list.Reserved {
		if target.Intersects(point, p) {
			return true
		}
	}
	return false
}

// FreePoints offers only empty directories. Mount rechecks them before use.
func FreePoints(list disks.Result, state target.State, active []string) ([]string, error) {
	sys := hostSystem()
	entries, err := os.ReadDir("/mnt")
	if err != nil {
		return nil, err
	}
	names := []string{}
	for _, entry := range entries {
		name := entry.Name()
		point := "/mnt/" + name
		if !entry.IsDir() || !isMountName(name) || Reserved(list, point) || mountPointFree(state, point, active) != "" {
			continue
		}
		dir, err := sys.bind(point)
		if err != nil {
			continue
		}
		contents, err := dir.entries()
		dir.close()
		if err == nil && len(contents) == 0 {
			names = append(names, name)
		}
	}
	return names, nil
}
