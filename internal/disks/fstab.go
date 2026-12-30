package disks

import (
	"path/filepath"
	"strings"
)

// fstabDevices returns the first field of every active fstab(5) line in file
// order. Blank lines and whole-line comments are skipped.
func fstabDevices(raw []byte) []string {
	var devices []string
	for _, line := range strings.Split(string(raw), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 || strings.HasPrefix(fields[0], "#") {
			continue
		}
		devices = append(devices, fields[0])
	}
	return devices
}

var unescape = strings.NewReplacer(`\040`, " ", `\011`, "\t", `\134`, "\\")

func reservedPoints(raw []byte) []string {
	var points []string
	for _, line := range strings.Split(string(raw), "\n") {
		f := strings.Fields(line)
		if len(f) > 1 && !strings.HasPrefix(f[0], "#") && strings.HasPrefix(f[1], "/mnt/") {
			points = append(points, filepath.Clean(unescape.Replace(f[1])))
		}
	}
	return points
}

func hasFstabEntry(devices []string, p *BlockDevice) bool {
	for _, raw := range devices {
		spec := unescape.Replace(raw)
		key, value, ok := strings.Cut(spec, "=")
		if ok {
			value = strings.Trim(value, "\"'")
			if value == "" {
				continue
			}
			switch strings.ToUpper(key) {
			case "UUID":
				if strings.EqualFold(value, p.UUID) {
					return true
				}
			case "PARTUUID":
				if strings.EqualFold(value, p.PartUUID) {
					return true
				}
			case "LABEL":
				if value == p.Label {
					return true
				}
			case "PARTLABEL":
				if value == p.PartLabel {
					return true
				}
			}
		}
		if spec == p.Path || strings.EqualFold(spec, "/dev/disk/by-uuid/"+p.UUID) || p.PartUUID != "" && strings.EqualFold(spec, "/dev/disk/by-partuuid/"+p.PartUUID) {
			return true
		}
		if strings.HasPrefix(spec, "/dev/") {
			if real, err := filepath.EvalSymlinks(spec); err == nil && real == p.Path {
				return true
			}
		}
	}
	return false
}
