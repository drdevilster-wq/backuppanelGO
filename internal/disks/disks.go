// Package disks detects the non-system disks that can hold backup targets.
package disks

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"strconv"
	"strings"
)

// Disk is an available target: a non-system disk with exactly one ext4
// partition that is not mounted or is mounted at a single /mnt/<name>.
type Disk struct {
	Label      string  `json:"label,omitempty"`
	Device     string  `json:"device"`     // whole disk, for example /dev/sdb
	Partition  string  `json:"partition"`  // the only partition
	UUID       string  `json:"uuid"`       // UUID of the ext4 filesystem
	SizeBytes  int64   `json:"size_bytes"` // size of the partition
	MountPoint *string `json:"mountpoint"` // null when not mounted
	InFstab    *bool   `json:"in_fstab"`   // null when /etc/fstab could not be read
}

// Conflict is one filesystem UUID found on several partitions. They cannot be
// told apart by UUID, so none of them is an available target.
type Conflict struct {
	UUID       string   `json:"uuid"`
	Partitions []string `json:"partitions"` // in lsblk order
}

// Result is the JSON document of the disks command.
type Result struct {
	Reserved  []string   `json:"-"`
	Disks     []Disk     `json:"disks"` // available targets in lsblk order
	Conflicts []Conflict `json:"conflicts,omitempty"`
	Warnings  []string   `json:"warnings,omitempty"`
}

// FstabPath is read to identify system-managed devices and paths.
const FstabPath = "/etc/fstab"

// List returns the backup-capable disks of the local host. Any doubt about
// which disk is the system disk is an error: no disk is then reported.
func List(ctx context.Context) (Result, error) {
	lsblkStdout, lsblkStderr, err := runLsblk(ctx)
	if err != nil {
		return Result{}, err
	}
	fstab, err := os.ReadFile(FstabPath)
	return evaluate(lsblkStdout, lsblkStderr, fstab, err)
}

// target is a disk with its only partition that passed every check so far.
type target struct {
	disk, partition *BlockDevice
	point           string // "" when not mounted
}

// evaluate is the pure part of List: lsblk output, its stderr, fstab and the
// error of reading it go in, the JSON document comes out.
func evaluate(lsblkStdout, lsblkStderr, fstab []byte, fstabErr error) (Result, error) {
	devices, err := parseLsblk(lsblkStdout)
	if err != nil {
		return Result{}, err
	}
	system, systemUUIDs, err := systemDisks(devices)
	if err != nil {
		return Result{}, err
	}
	result := Result{Disks: []Disk{}}
	if warning := oneLine(string(lsblkStderr)); warning != "" {
		result.Warnings = append(result.Warnings, warning)
	}
	var entries []string
	switch fstabErr {
	case nil:
		entries = fstabDevices(fstab)
		result.Reserved = reservedPoints(fstab)
	default:
		if !errors.Is(fstabErr, fs.ErrNotExist) {
			result.Warnings = append(result.Warnings, fmt.Sprintf("cannot read %s: %v", FstabPath, fstabErr))
		}
	}

	// UUIDs are indexed over the whole tree before any filtering: a UUID that
	// another device carries, mounted or not, system or not, identifies nothing.
	uuids := indexUUIDs(devices)
	var targets []target
	seen := make(map[[2]string]bool)
	for _, disk := range devices {
		partition, ok := candidate(disk, system[disk])
		if !ok {
			continue
		}
		uuid := strings.ToLower(partition.UUID)
		if systemUUIDs[uuid] {
			result.Warnings = append(result.Warnings, fmt.Sprintf(
				"%s skipped: its filesystem UUID is also used by a system filesystem", partition.Path))
			continue
		}
		point, ok := mountPoint(partition)
		if !ok {
			result.Warnings = append(result.Warnings, fmt.Sprintf("%s is not available: mounted at %s",
				partition.Path, strings.Join(nonEmpty(partition.MountPoints), ", ")))
			continue
		}
		// The same device may be listed more than once; that is not a conflict.
		identity := [2]string{partition.Path, uuid}
		if seen[identity] {
			continue
		}
		seen[identity] = true
		targets = append(targets, target{disk: disk, partition: partition, point: point})
	}

	reported := make(map[string]bool)
	for _, item := range targets {
		uuid := strings.ToLower(item.partition.UUID)
		carriers := uuids[uuid]
		if len(carriers) < 2 {
			result.Disks = append(result.Disks, item.describe(entries, fstabErr == nil))
			continue
		}
		if !reported[uuid] {
			reported[uuid] = true
			result.Conflicts = append(result.Conflicts, Conflict{UUID: item.partition.UUID, Partitions: carriers})
		}
	}
	return result, nil
}

// indexUUIDs lists, for every UUID in the lsblk tree, the devices carrying it
// in tree order. A device listed twice is named once.
func indexUUIDs(devices []*BlockDevice) map[string][]string {
	index := make(map[string][]string)
	seen := make(map[[2]string]bool)
	var walk func(node *BlockDevice)
	walk = func(node *BlockDevice) {
		uuid := strings.ToLower(node.UUID)
		identity := [2]string{node.Path, uuid}
		if uuid != "" && node.Path != "" && !seen[identity] {
			seen[identity] = true
			index[uuid] = append(index[uuid], node.Path)
		}
		for _, child := range node.Children {
			walk(child)
		}
	}
	for _, device := range devices {
		walk(device)
	}
	return index
}

// describe turns the target into the JSON element of the disks list.
func (item target) describe(fstab []string, fstabReadable bool) Disk {
	found := Disk{
		Label: item.partition.Label, Device: item.disk.Path, Partition: item.partition.Path, UUID: item.partition.UUID,
		SizeBytes: int64(item.partition.Size),
	}
	if item.point != "" {
		point := item.point
		found.MountPoint = &point
	}
	if fstabReadable {
		present := hasFstabEntry(fstab, item.partition)
		found.InFstab = &present
	}
	return found
}

// systemDisks marks the top-level ancestor of every device that carries a
// boot-critical filesystem and collects the filesystem UUIDs of those devices.
// Every such chain is checked on its own: each must end in a disk, and one of
// them must carry the root filesystem. Otherwise the system disk is unknown
// and no disk is safe.
func systemDisks(devices []*BlockDevice) (system map[*BlockDevice]bool, uuids map[string]bool, err error) {
	system, uuids = make(map[*BlockDevice]bool), make(map[string]bool)
	var rootFound bool
	var detached []string
	var walk func(node, top *BlockDevice)
	walk = func(node, top *BlockDevice) {
		for _, point := range node.MountPoints {
			if !isCriticalMount(point) {
				continue
			}
			system[top] = true
			if uuid := strings.ToLower(node.UUID); uuid != "" {
				uuids[uuid] = true
			}
			if point == "/" {
				rootFound = true
			}
			if top.Type != "disk" {
				detached = append(detached, fmt.Sprintf("%s at %s", node.Path, point))
			}
		}
		for _, child := range node.Children {
			walk(child, top)
		}
	}
	for _, top := range devices {
		walk(top, top)
	}
	switch {
	case len(detached) > 0:
		return nil, nil, fmt.Errorf("system disk is not identified: no disk above %s in the lsblk output",
			strings.Join(detached, "; "))
	case !rootFound:
		return nil, nil, errors.New("system disk is not identified: the root filesystem is not traced to a disk in the lsblk output")
	}
	return system, uuids, nil
}

// isCriticalMount reports whether a mount point belongs to the running system.
func isCriticalMount(point string) bool {
	switch point {
	case "/", "[SWAP]", "/boot", "/boot/efi", "/efi", "/usr":
		return true
	}
	return false
}

// candidate returns the partition when the disk is not a system disk and holds
// nothing but one ext4 partition with a known path, UUID and size.
func candidate(disk *BlockDevice, isSystem bool) (*BlockDevice, bool) {
	if isSystem || disk.Type != "disk" || len(disk.Children) != 1 {
		return nil, false
	}
	partition := disk.Children[0]
	if partition == nil || partition.Type != "part" || !strings.EqualFold(partition.FSType, "ext4") ||
		partition.UUID == "" || partition.Size <= 0 || partition.Size > disk.Size || disk.Size-partition.Size > 2<<20 || len(partition.Children) != 0 ||
		!hasOwnPath(disk) || !hasOwnPath(partition) || !isPartitionOf(disk.Name, partition.Name) {
		return nil, false
	}
	return partition, true
}

// hasOwnPath reports whether lsblk names the device consistently: NAME sdb1
// goes with PATH /dev/sdb1. A path that does not belong to the name says
// nothing about the relation between a partition and its disk.
func hasOwnPath(device *BlockDevice) bool {
	return device.Name != "" && device.Path == "/dev/"+device.Name
}

// isPartitionOf reports whether the kernel names partition as a partition of
// disk: sdb → sdb1, and nvme0n1 → nvme0n1p1 because its name ends with a digit.
// A common prefix is not enough: sdbad1 belongs to the disk sdbad.
func isPartitionOf(disk, partition string) bool {
	rest, ok := strings.CutPrefix(partition, disk)
	if !ok || disk == "" || rest == "" {
		return false
	}
	if isDigit(disk[len(disk)-1]) {
		if rest, ok = strings.CutPrefix(rest, "p"); !ok {
			return false
		}
	}
	number, err := strconv.ParseUint(rest, 10, 32)
	return err == nil && number > 0 && rest[0] != '0'
}

func isDigit(char byte) bool {
	return '0' <= char && char <= '9'
}

// mountPoint returns the mount point of an available partition: not mounted,
// or mounted at exactly one directory directly under /mnt. Every mount point
// counts: one outside /mnt/<name>, or a second point, makes it unavailable.
func mountPoint(partition *BlockDevice) (string, bool) {
	point := ""
	for _, mounted := range partition.MountPoints {
		if mounted == "" {
			continue
		}
		cleaned := path.Clean(mounted)
		if !isMntDirectory(cleaned) || (point != "" && point != cleaned) {
			return "", false
		}
		point = cleaned
	}
	return point, true
}

// isMntDirectory reports whether point is /mnt/<name> with a single name.
func isMntDirectory(point string) bool {
	name, ok := strings.CutPrefix(point, "/mnt/")
	return ok && name != "" && !strings.Contains(name, "/")
}

func nonEmpty(points []string) []string {
	var filled []string
	for _, point := range points {
		if point != "" {
			filled = append(filled, point)
		}
	}
	return filled
}

func oneLine(text string) string {
	return strings.Join(strings.Fields(text), " ")
}
