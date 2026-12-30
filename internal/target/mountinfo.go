package target

import (
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
)

// mountInfo is one line of /proc/self/mountinfo.
type mountInfo struct {
	ID      string // mount ID
	Device  string // major:minor of the device the filesystem lives on
	Root    string // directory of the filesystem that is mounted
	Point   string // where it is mounted
	Options string // per-mount options, rw,relatime,...
	FSType  string
	Source  string // device name as it was passed to mount(2)
	Super   string // superblock options, rw,...
}

func readMounts(file string) ([]mountInfo, error) {
	raw, err := os.ReadFile(file)
	if err != nil {
		return nil, fmt.Errorf("target: cannot read %s: %w", file, err)
	}
	mounts, err := parseMountinfo(raw)
	if err != nil {
		return nil, fmt.Errorf("target: %s: %w", file, err)
	}
	return mounts, nil
}

// parseMountinfo reads the lines of mountinfo. The root, the mount point and
// the source may carry octal escapes such as \040 for a space.
func parseMountinfo(raw []byte) ([]mountInfo, error) {
	var mounts []mountInfo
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
func parseMountLine(line string) (mountInfo, error) {
	fields := strings.Split(line, " ")
	separator := slices.Index(fields, "-")
	if separator < 6 || len(fields) < separator+3 {
		return mountInfo{}, fmt.Errorf("malformed line %q", line)
	}
	mount := mountInfo{
		ID: fields[0], Device: fields[2], Root: unescape(fields[3]), Point: unescape(fields[4]),
		Options: fields[5], FSType: fields[separator+1], Source: unescape(fields[separator+2]),
	}
	if len(fields) > separator+3 {
		mount.Super = fields[separator+3]
	}
	major, minor, ok := strings.Cut(mount.Device, ":")
	if !ok || !isNumber(mount.ID) || !isNumber(fields[1]) || !isNumber(major) || !isNumber(minor) {
		return mountInfo{}, fmt.Errorf("malformed line %q", line)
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

// unescape turns the octal escapes of mountinfo into bytes.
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
