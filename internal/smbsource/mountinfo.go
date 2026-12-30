package smbsource

import (
	"fmt"
	"strconv"
	"strings"
)

// mountEntry is one line of the mount table.
type mountEntry struct {
	ID      string // mount ID
	Device  string // "major:minor" of the filesystem
	Root    string // directory of the filesystem that is mounted
	Point   string // where it is mounted
	Options string // per-mount options: ro,nosuid,relatime,...
	FSType  string
	Source  string // the device name as it was passed to mount(2)
	Super   string // superblock options: ro,vers=3.1.1,...
}

// parseMountinfo reads the lines of the mount table. The root, the mount
// point and the source may carry octal escapes such as \040 for a space.
func parseMountinfo(raw []byte) ([]mountEntry, error) {
	var mounts []mountEntry
	for number, line := range strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		mount, err := parseMountLine(line)
		if err != nil {
			return nil, fmt.Errorf("line %d: %w", number+1, err)
		}
		mounts = append(mounts, mount)
	}
	return mounts, nil
}

// parseMountLine reads
//
//	id parent device root point options [optional fields…] - type source [super options…]
func parseMountLine(line string) (mountEntry, error) {
	fields := strings.Split(line, " ")
	separator := -1
	for i, field := range fields {
		if field == "-" {
			separator = i
			break
		}
	}
	if separator < 6 || len(fields) < separator+3 {
		return mountEntry{}, fmt.Errorf("malformed line %q", line)
	}
	mount := mountEntry{
		ID: fields[0], Device: fields[2], Root: unescape(fields[3]), Point: unescape(fields[4]),
		Options: fields[5], FSType: fields[separator+1], Source: unescape(fields[separator+2]),
	}
	if len(fields) > separator+3 {
		mount.Super = fields[separator+3]
	}
	major, minor, ok := strings.Cut(mount.Device, ":")
	if !ok || !isNumber(mount.ID) || !isNumber(fields[1]) || !isNumber(major) || !isNumber(minor) {
		return mountEntry{}, fmt.Errorf("malformed line %q", line)
	}
	return mount, nil
}

func isNumber(text string) bool {
	if text == "" {
		return false
	}
	for _, char := range text {
		if char < '0' || char > '9' {
			return false
		}
	}
	return true
}

// unescape turns the octal escapes of the mount table into bytes.
func unescape(text string) string {
	if !strings.Contains(text, `\`) {
		return text
	}
	var result strings.Builder
	for i := 0; i < len(text); i++ {
		if text[i] == '\\' && i+3 < len(text) {
			if value, err := strconv.ParseUint(text[i+1:i+4], 8, 8); err == nil {
				result.WriteByte(byte(value))
				i += 3
				continue
			}
		}
		result.WriteByte(text[i])
	}
	return result.String()
}

// at returns the filesystems mounted exactly at point.
func at(mounts []mountEntry, point string) []mountEntry {
	var found []mountEntry
	for _, mount := range mounts {
		if mount.Point == point {
			found = append(found, mount)
		}
	}
	return found
}

// inside returns the filesystems mounted below point.
func inside(mounts []mountEntry, point string) []mountEntry {
	var found []mountEntry
	for _, mount := range mounts {
		if strings.HasPrefix(mount.Point, point+"/") {
			found = append(found, mount)
		}
	}
	return found
}

// hasOption reports whether options, a list separated by commas, carries
// name as a whole option.
func hasOption(options, name string) bool {
	for _, option := range strings.Split(options, ",") {
		if option == name {
			return true
		}
	}
	return false
}

// optionValue is the value of key in options, a list separated by commas.
func optionValue(options, key string) (string, bool) {
	for _, option := range strings.Split(options, ",") {
		if name, value, found := strings.Cut(option, "="); found && name == key {
			return value, true
		}
	}
	return "", false
}

// smb3 reports whether version is an SMB 3.0 or later dialect as the mount
// table names it.
func smb3(version string) bool {
	switch version {
	case "3", "3.0", "3.02", "3.0.2", "3.1.1", "3.11":
		return true
	}
	return false
}

// verifyMounted reports why the mount table does not show the mount that
// was asked for: exactly one filesystem at point, of type cifs, with the
// service as its source, read-only with every flag that was asked for
// among the per-mount options, and SMB 3.0 or later. The superblock
// options supply the dialect. CIFS may show rw there even for a ro mount.
func verifyMounted(mounts []mountEntry, point, unc string) (mountEntry, string) {
	found := at(mounts, point)
	if len(found) != 1 {
		return mountEntry{}, fmt.Sprintf("%d filesystems are mounted at %s, expected the one that was asked for", len(found), point)
	}
	mount := found[0]
	if mount.FSType != "cifs" || mount.Source != unc || mount.Root != "/" {
		return mountEntry{}, fmt.Sprintf("%s shows %s %s with root %s; expected cifs %s with root /", point, mount.FSType, mount.Source, mount.Root, unc)
	}
	if reason := verifyOptions(mount.Options, mount.Super); reason != "" {
		return mountEntry{}, reason
	}
	if nested := inside(mounts, point); len(nested) != 0 {
		return mountEntry{}, fmt.Sprintf("%s is mounted inside %s", nested[0].Point, point)
	}
	return mount, ""
}

// verifyOptions reports why the options of the mount are not the ones that
// were asked for.
func verifyOptions(perMount, super string) string {
	for _, flag := range strings.Split(MountFlags, ",") {
		if !hasOption(perMount, flag) {
			return fmt.Sprintf("the mount is mounted without %s", flag)
		}
	}
	if hasOption(perMount, "rw") {
		return "the filesystem is not read-only"
	}
	version, found := optionValue(super, "vers")
	if !found || !smb3(version) {
		return "the filesystem is not mounted with SMB 3.0 or later"
	}
	return ""
}

// ownMount is the mount the operation made at point, or the reason why
// nothing there may be unmounted: several filesystems, a filesystem of
// another kind, source or root, one that is not the one the verification
// recorded, or one with a filesystem mounted inside it.
func ownMount(mounts []mountEntry, point, unc, mountID string) (*mountEntry, string) {
	if nested := inside(mounts, point); len(nested) != 0 {
		return nil, fmt.Sprintf("%s is mounted inside it", nested[0].Point)
	}
	found := at(mounts, point)
	switch len(found) {
	case 0:
		return nil, ""
	case 1:
		mount := found[0]
		if mount.FSType != "cifs" || mount.Source != unc || mount.Root != "/" || (mountID != "" && mount.ID != mountID) {
			return nil, fmt.Sprintf("it shows %s %s with root %s, not the mount the operation made", mount.FSType, mount.Source, mount.Root)
		}
		return &mount, ""
	default:
		return nil, fmt.Sprintf("%d filesystems are mounted at it", len(found))
	}
}
