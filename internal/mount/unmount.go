package mount

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/drdevilster-wq/backuppanelGO/internal/disks"
	"github.com/drdevilster-wq/backuppanelGO/internal/target"
)

// UnmountRequest is what Unmount has to know.
type UnmountRequest struct {
	UUID string // the ext4 filesystem the administrator expects
	// ActivePaths are the target roots of the jobs that are active now:
	// running, queued, or holding a lock on their disk. A disk under one of
	// them is not unmounted. Idle jobs are not listed here, so their disk
	// may be unmounted. Each path must be strict.
	ActivePaths []string
}

// Unmount unmounts the ext4 filesystem with the expected UUID from its
// mount point under /mnt. The directory under /mnt is kept.
//
// A nil error means the operation ran and Result.OK is the outcome. An error
// means it could not be decided; nothing is changed in that case.
func Unmount(ctx context.Context, req UnmountRequest) (Result, error) {
	serializer.Lock()
	defer serializer.Unlock()
	return unmountWith(ctx, req, DefaultOptions(), hostSystem())
}

func unmountWith(ctx context.Context, req UnmountRequest, opt Options, sys system) (Result, error) {
	if ctx == nil {
		return Result{}, errors.New("mount: nil context")
	}
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	if err := sys.supported(); err != nil {
		return Result{}, err
	}
	result := Result{Action: "unmount", UUID: req.UUID}
	if req.UUID == "" {
		return refused(result, "the expected UUID of the disk is required"), nil
	}
	for _, path := range req.ActivePaths {
		if !target.IsStrictPath(path) {
			return refused(result, fmt.Sprintf("the active path %q is not a strict path", path)), nil
		}
	}

	// Fresh state, every time.
	listed, err := sys.listDisks(ctx)
	if err != nil {
		return Result{}, fmt.Errorf("mount: %w", err)
	}
	state, err := sys.readState(opt.MountInfo, opt.PBSConfig)
	if err != nil {
		return Result{}, fmt.Errorf("mount: %w", err)
	}
	plan, result := planUnmount(req, listed, state)
	if !plan.allowed {
		return result, nil
	}
	if reason, err := protectedPathsClear(sys, state.Datastores, req.ActivePaths); err != nil {
		return Result{}, fmt.Errorf("mount: %w", err)
	} else if reason != "" {
		return refused(result, reason), nil
	}

	// The mount point is bound to a descriptor opened without following a
	// symbolic link: what is unmounted is what was looked at.
	bound, err := sys.bind(plan.mountPoint)
	if err != nil {
		return Result{}, fmt.Errorf("mount: cannot bind %s: %w", plan.mountPoint, err)
	}
	defer bound.close()
	visible, err := bound.device()
	if err != nil {
		return Result{}, fmt.Errorf("mount: cannot identify %s: %w", plan.mountPoint, err)
	}
	if visible != plan.device {
		return refused(result, fmt.Sprintf("%s shows device %s, the mount table says %s", plan.mountPoint, visible, plan.device)), nil
	}
	// The content of the mount point must not look like a PBS datastore.
	names, err := bound.entries()
	if err != nil {
		return Result{}, fmt.Errorf("mount: cannot read %s: %w", plan.mountPoint, err)
	}
	if signs := datastoreSigns(names); len(signs) > 0 {
		if signs[0] == ".chunks" {
			return refused(result, fmt.Sprintf("%s contains %s: it is a PBS datastore", plan.mountPoint, strings.Join(signs, ", "))), nil
		}
		return refused(result, fmt.Sprintf("%s contains %s: it may be a PBS datastore, manual check required",
			plan.mountPoint, strings.Join(signs, ", "))), nil
	}

	// The device node of the partition must be the device of the mount.
	device, err := sys.device(plan.partition)
	if err != nil {
		return Result{}, fmt.Errorf("mount: %w", err)
	}
	if device != plan.device {
		return refused(result, fmt.Sprintf("%s is device %s, but %s is mounted on device %s",
			plan.partition, device, plan.mountPoint, plan.device)), nil
	}
	if opt.DryRun {
		return refused(result, "dry run: nothing was changed"), nil
	}

	// Right before the system call the state is read once more in full, and
	// the descriptor of this process is closed first: an open descriptor
	// would keep the filesystem busy and make the unmount fail. The name
	// that goes to umount(2) is the validated absolute path, never
	// /proc/self/fd/N, which is a symbolic link.
	if err := bound.close(); err != nil {
		return Result{}, fmt.Errorf("mount: cannot release %s: %w", plan.mountPoint, err)
	}
	if listed, err = sys.listDisks(ctx); err != nil {
		return Result{}, fmt.Errorf("mount: the state changed before the unmount and cannot be read: %w", err)
	}
	if state, err = sys.readState(opt.MountInfo, opt.PBSConfig); err != nil {
		return Result{}, fmt.Errorf("mount: the state changed before the unmount and cannot be read: %w", err)
	}
	if fresh, freshResult := planUnmount(req, listed, state); !fresh.allowed {
		return refused(result, "the state changed before the unmount: "+strings.Join(freshResult.Reasons, "; ")), nil
	} else if fresh.mountPoint != plan.mountPoint || fresh.partition != plan.partition || fresh.device != plan.device {
		return refused(result, "the state changed before the unmount: the disk is no longer the one that was checked"), nil
	}
	if reason, err := protectedPathsClear(sys, state.Datastores, req.ActivePaths); err != nil {
		return Result{}, fmt.Errorf("mount: %w", err)
	} else if reason != "" {
		return refused(result, "the state changed before the unmount: "+reason), nil
	}
	recheck, err := sys.bind(plan.mountPoint)
	if err != nil {
		return refused(result, fmt.Sprintf("the state changed before the unmount: cannot open %s: %v", plan.mountPoint, err)), nil
	}
	visibleAgain, err := recheck.device()
	recheck.close()
	if err != nil {
		return Result{}, fmt.Errorf("mount: cannot identify %s: %w", plan.mountPoint, err)
	}
	if visibleAgain != plan.device {
		return refused(result, fmt.Sprintf("the state changed before the unmount: %s shows device %s, the mount table says %s",
			plan.mountPoint, visibleAgain, plan.device)), nil
	}

	if err := sys.unmount(plan.mountPoint); err != nil {
		return refused(result, fmt.Sprintf("unmount failed: %v", err)), nil
	}

	// Verify: the mount is gone, nothing is mounted inside, the directory
	// is still there and is a plain directory again.
	after, err := sys.readState(opt.MountInfo, opt.PBSConfig)
	if err != nil {
		return Result{}, fmt.Errorf("mount: unmounted, but the result cannot be verified: %w", err)
	}
	if reason := verifyUnmounted(after, plan.mountPoint); reason != "" {
		return refused(result, "unmounted, but the verification failed: "+reason), nil
	}
	kind, err := sys.inspect(plan.mountPoint)
	if err != nil {
		return Result{}, fmt.Errorf("mount: cannot inspect %s: %w", plan.mountPoint, err)
	}
	if kind != "dir" {
		return refused(result, fmt.Sprintf("unmounted, but %s is not a plain directory any more: the directory is meant to be kept",
			plan.mountPoint)), nil
	}
	if listed, err = sys.listDisks(ctx); err != nil {
		return Result{}, fmt.Errorf("mount: unmounted, but the disks cannot be verified: %w", err)
	}
	if reason := verifyListedUnmounted(listed, req.UUID, plan.partition); reason != "" {
		return refused(result, "unmounted, but the verification failed: "+reason), nil
	}
	result.OK, result.Mount, result.InFstab = true, plan.mountPoint, inFstab(listed, req.UUID)
	return result, nil
}

// unmountPlan is what planUnmount decided.
type unmountPlan struct {
	allowed    bool
	partition  string
	device     string
	mountPoint string
}

// planUnmount applies every rule of the unmount that needs no change.
func planUnmount(req UnmountRequest, listed disks.Result, state target.State) (unmountPlan, Result) {
	result := Result{Action: "unmount", UUID: req.UUID}
	var disk *disks.Disk
	for i := range listed.Disks {
		if strings.EqualFold(listed.Disks[i].UUID, req.UUID) {
			if disk != nil {
				result.Reasons = []string{fmt.Sprintf("several available disks have UUID %s", req.UUID)}
				return unmountPlan{}, result
			}
			disk = &listed.Disks[i]
		}
	}
	for _, conflict := range listed.Conflicts {
		if strings.EqualFold(conflict.UUID, req.UUID) {
			result.Reasons = []string{fmt.Sprintf("UUID %s is carried by %s: the disk cannot be identified",
				req.UUID, strings.Join(conflict.Partitions, ", "))}
			return unmountPlan{}, result
		}
	}
	if disk == nil {
		result.Reasons = []string{fmt.Sprintf(
			"no available disk has UUID %s: it is missing, a system disk, mounted outside /mnt/<name> or not an ext4 disk with one partition", req.UUID)}
		return unmountPlan{}, result
	}
	result.Device, result.InFstab = disk.Partition, disk.InFstab
	if disk.InFstab == nil || *disk.InFstab {
		return unmountPlan{}, refused(result, "Управление недоступно: есть запись в fstab или файл не прочитан")
	}
	if disk.MountPoint == nil {
		result.Reasons = []string{fmt.Sprintf("%s is not mounted", disk.Partition)}
		return unmountPlan{}, result
	}
	mountPoint := *disk.MountPoint
	var mount *target.MountPoint
	for i := range state.Mounts {
		if state.Mounts[i].Point == mountPoint {
			if mount != nil {
				result.Reasons = []string{fmt.Sprintf("several filesystems are mounted at %s", mountPoint)}
				return unmountPlan{}, result
			}
			mount = &state.Mounts[i]
		}
	}
	if mount == nil {
		result.Reasons = []string{fmt.Sprintf("%s is listed as mounted, but the mount table does not show it", mountPoint)}
		return unmountPlan{}, result
	}
	if mount.FSType != "ext4" || mount.Root != "/" {
		result.Reasons = []string{fmt.Sprintf("%s is %s with root %s, not an ext4 filesystem mounted at its root",
			mountPoint, mount.FSType, mount.Root)}
		return unmountPlan{}, result
	}
	for _, other := range state.Mounts {
		switch {
		case other.ID == mount.ID:
		case other.Device == mount.Device:
			result.Reasons = []string{fmt.Sprintf("the device of %s is also mounted at %s: a bind mount", mountPoint, other.Point)}
			return unmountPlan{}, result
		case strings.HasPrefix(other.Point, mountPoint+"/"):
			result.Reasons = []string{fmt.Sprintf("%s is mounted inside %s", other.Point, mountPoint)}
			return unmountPlan{}, result
		}
	}
	for _, store := range state.Datastores {
		if target.Intersects(store.Path, mountPoint) {
			result.Reasons = []string{fmt.Sprintf("the PBS datastore %q at %s intersects %s: manual check required",
				store.Name, store.Path, mountPoint)}
			return unmountPlan{}, result
		}
	}
	for _, path := range req.ActivePaths {
		if target.Intersects(path, mountPoint) {
			result.Reasons = []string{fmt.Sprintf("the active path %s intersects %s", path, mountPoint)}
			return unmountPlan{}, result
		}
	}
	return unmountPlan{allowed: true, partition: disk.Partition, device: mount.Device, mountPoint: mountPoint}, result
}

// datastoreSigns lists the entries of a directory that point at a PBS
// datastore, in the order the disk lists them.
func datastoreSigns(names []string) []string {
	var signs []string
	for _, name := range names {
		switch name {
		case ".chunks", "ns", "vm", "ct":
			signs = append(signs, name)
		}
	}
	return signs
}

// verifyUnmounted reports why the mount point is not unmounted.
func verifyUnmounted(state target.State, mountPoint string) string {
	for _, m := range state.Mounts {
		switch {
		case m.Point == mountPoint:
			return fmt.Sprintf("%s is still a mount point of %s", mountPoint, m.Source)
		case strings.HasPrefix(m.Point, mountPoint+"/"):
			return fmt.Sprintf("%s is mounted inside %s", m.Point, mountPoint)
		}
	}
	return ""
}

// verifyListedUnmounted reports why the disks are not listed as the unmount
// left them: the disk must be there and not mounted.
func verifyListedUnmounted(listed disks.Result, uuid, partition string) string {
	for _, disk := range listed.Disks {
		if strings.EqualFold(disk.UUID, uuid) {
			if disk.Partition != partition {
				return fmt.Sprintf("%s is listed as %s after the unmount", partition, disk.Partition)
			}
			if disk.MountPoint != nil {
				return fmt.Sprintf("%s is still listed as mounted at %s after the unmount", partition, *disk.MountPoint)
			}
			return ""
		}
	}
	return fmt.Sprintf("UUID %s is not listed after the unmount", uuid)
}
