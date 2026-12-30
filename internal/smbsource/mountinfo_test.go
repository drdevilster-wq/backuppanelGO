package smbsource

import (
	"strings"
	"testing"
)

// TestParseMountinfo reads the mount table: the escapes of a space and a
// backslash, the optional fields, the superblock options, and what is not a
// line of the table.
func TestParseMountinfo(t *testing.T) {
	raw := "1 0 0:1 / rw,relatime shared:1 - ext4 /dev/sda1 rw,errors=remount-ro\n" +
		"25 1 0:22 / /run rw,nosuid,nodev,noexec,relatime shared:5 - tmpfs tmpfs rw,size=…\n" +
		"60 25 0:45 / /run/backup-panel/smb/op-1/mnt ro,nosuid,nodev,noexec,relatime shared:7 master:8 - cifs //192.168.0.234/Общая\\040папка$ ro,vers=3.1.1,cache=strict,username=backupuser,uid=0\n" +
		"61 60 0:46 / /run/backup-panel/smb/op-1/mnt/\\134dir rw shared:9 - tmpfs tmpfs rw\n" +
		"\n"
	mounts, err := parseMountinfo([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	if len(mounts) != 4 {
		t.Fatalf("%d mounts; want 4", len(mounts))
	}
	cifs := mounts[2]
	if cifs.ID != "60" || cifs.Device != "0:45" || cifs.Root != "/" || cifs.Point != "/run/backup-panel/smb/op-1/mnt" ||
		cifs.Options != "ro,nosuid,nodev,noexec,relatime" || cifs.FSType != "cifs" || cifs.Source != "//192.168.0.234/Общая папка$" ||
		cifs.Super != "ro,vers=3.1.1,cache=strict,username=backupuser,uid=0" {
		t.Errorf("parsed = %+v", cifs)
	}
	if mounts[3].Point != `/run/backup-panel/smb/op-1/mnt/\dir` {
		t.Errorf("the backslash escape is not read: %q", mounts[3].Point)
	}
	for _, bad := range []string{
		"garbage\n",
		"1 0 0:1 / rw - ext4\n",
		"1 0 0:1 / rw shared:1 - ext4\n",
		"x 0 0:1 / rw - ext4 /dev/sda\n",
		"1 0 x:1 / rw - ext4 /dev/sda\n",
	} {
		if _, err := parseMountinfo([]byte(bad)); err == nil {
			t.Errorf("parseMountinfo(%q) = nil; want an error", bad)
		}
	}
	if empty, err := parseMountinfo(nil); err != nil || len(empty) != 0 {
		t.Errorf("an empty table = %v, %v", empty, err)
	}
}

// TestVerifyMounted is the mount table against the mount that was asked for:
// exactly one cifs filesystem of the service at the point, read-only with
// every flag, SMB 3.0 or later, and nothing mounted inside it.
func TestVerifyMounted(t *testing.T) {
	point, unc := "/run/backup-panel/smb/op-1/mnt", "//192.168.0.234/share"
	entry := func(id, options, super, source string) mountEntry {
		return mountEntry{ID: id, Device: "0:45", Root: "/", Point: point, Options: options, FSType: "cifs", Source: source, Super: super}
	}
	good := entry("60", "ro,nosuid,nodev,noexec,relatime", "ro,vers=3.1.1,cache=strict", unc)
	for _, version := range []string{"3", "3.0", "3.02", "3.0.2", "3.1.1", "3.11"} {
		if _, reason := verifyMounted([]mountEntry{entry("60", "ro,nosuid,nodev,noexec", "rw,vers="+version, unc)}, point, unc); reason != "" {
			t.Errorf("vers=%s is refused: %s", version, reason)
		}
	}
	for _, test := range []struct {
		name   string
		mounts []mountEntry
		reason string
	}{
		{"nothing", nil, "0 filesystems are mounted"},
		{"two", []mountEntry{good, entry("61", "ro,nosuid,nodev,noexec", "ro,vers=3", unc)}, "2 filesystems are mounted"},
		{"another type", []mountEntry{{ID: "60", Device: "0:45", Root: "/", Point: point, Options: "ro", FSType: "nfs", Source: unc}}, "shows nfs"},
		{"another share", []mountEntry{entry("60", "ro,nosuid,nodev,noexec", "ro,vers=3", "//192.168.0.234/other")}, "expected cifs //192.168.0.234/share"},
		{"a bind", []mountEntry{{ID: "60", Device: "0:45", Root: "/sub", Point: point, Options: "ro,nosuid,nodev,noexec", FSType: "cifs", Source: unc, Super: "ro,vers=3"}}, "with root /sub"},
		{"read-write per mount", []mountEntry{entry("60", "rw,nosuid,nodev,noexec", "ro,vers=3", unc)}, "without ro"},
		{"without nosuid", []mountEntry{entry("60", "ro,nodev,noexec", "ro,vers=3", unc)}, "without nosuid"},
		{"without nodev", []mountEntry{entry("60", "ro,nosuid,noexec", "ro,vers=3", unc)}, "without nodev"},
		{"without noexec", []mountEntry{entry("60", "ro,nosuid,nodev", "ro,vers=3", unc)}, "without noexec"},
		{"SMB 2.1", []mountEntry{entry("60", "ro,nosuid,nodev,noexec", "ro,vers=2.1", unc)}, "SMB 3.0 or later"},
		{"SMB 1", []mountEntry{entry("60", "ro,nosuid,nodev,noexec", "ro,vers=1.0", unc)}, "SMB 3.0 or later"},
		{"no version", []mountEntry{entry("60", "ro,nosuid,nodev,noexec", "ro", unc)}, "SMB 3.0 or later"},
		{"something inside", []mountEntry{good, {ID: "61", Device: "0:46", Root: "/", Point: point + "/sub", Options: "ro", FSType: "tmpfs", Source: "tmpfs"}}, "is mounted inside"},
	} {
		t.Run(test.name, func(t *testing.T) {
			found, reason := verifyMounted(test.mounts, point, unc)
			if !strings.Contains(reason, test.reason) || found.ID != "" {
				t.Errorf("verifyMounted = %+v, %q; want it to say %q", found, reason, test.reason)
			}
		})
	}
	for _, test := range []struct {
		name   string
		mounts []mountEntry
	}{
		{"the mount", []mountEntry{good}},
		{"the mount among others", []mountEntry{{ID: "1", Device: "0:1", Root: "/", Point: "/", Options: "rw", FSType: "ext4", Source: "/dev/sda1"}, good, {ID: "2", Device: "0:22", Root: "/", Point: "/run", Options: "rw", FSType: "tmpfs", Source: "tmpfs"}}},
		{"a sibling mount", []mountEntry{good, {ID: "61", Device: "0:46", Root: "/", Point: "/run/backup-panel/smb/op-2/mnt", Options: "ro", FSType: "cifs", Source: unc}}},
	} {
		t.Run(test.name, func(t *testing.T) {
			found, reason := verifyMounted(test.mounts, point, unc)
			if reason != "" || found.ID != "60" {
				t.Errorf("verifyMounted = %+v, %q; want the mount", found, reason)
			}
		})
	}
}

// TestOwnMount is what may be unmounted at the mount point: the one the
// operation made, by its type, its service, its root and, once known, its
// ID.
func TestOwnMount(t *testing.T) {
	point, unc := "/run/backup-panel/smb/op-1/mnt", "//192.168.0.234/share"
	entry := func(id, fstype, source, root string) mountEntry {
		return mountEntry{ID: id, Device: "0:45", Root: root, Point: point, Options: "ro", FSType: fstype, Source: source}
	}
	if own, reason := ownMount(nil, point, unc, ""); own != nil || reason != "" {
		t.Errorf("nothing mounted: %+v, %q; want nothing to unmount", own, reason)
	}
	for _, known := range []string{"", "60"} {
		if own, reason := ownMount([]mountEntry{entry("60", "cifs", unc, "/")}, point, unc, known); own == nil || own.ID != "60" || reason != "" {
			t.Errorf("the mount the operation made (known %q): %+v, %q", known, own, reason)
		}
	}
	for _, test := range []struct {
		name   string
		mounts []mountEntry
		known  string
		reason string
	}{
		{"another type", []mountEntry{entry("60", "nfs", unc, "/")}, "", "not the mount the operation made"},
		{"another service", []mountEntry{entry("60", "cifs", "//192.168.0.234/other", "/")}, "", "not the mount the operation made"},
		{"another root", []mountEntry{entry("60", "cifs", unc, "/sub")}, "", "with root /sub, not the mount the operation made"},
		{"another ID", []mountEntry{entry("61", "cifs", unc, "/")}, "60", "not the mount the operation made"},
		{"two", []mountEntry{entry("60", "cifs", unc, "/"), entry("61", "cifs", unc, "/")}, "60", "2 filesystems are mounted"},
		{"something inside", []mountEntry{entry("60", "cifs", unc, "/"), {ID: "61", Device: "0:46", Root: "/", Point: point + "/sub", FSType: "tmpfs", Source: "tmpfs"}}, "60", "is mounted inside it"},
	} {
		t.Run(test.name, func(t *testing.T) {
			if own, reason := ownMount(test.mounts, point, unc, test.known); own != nil || !strings.Contains(reason, test.reason) {
				t.Errorf("ownMount = %+v, %q; want it to say %q", own, reason, test.reason)
			}
		})
	}
}

func TestOptionHelpers(t *testing.T) {
	if hasOption("ro,nosuid", "ro") != true || hasOption("ro,nosuid", "r") != false || hasOption("rw", "rw") != true || hasOption("rw", "ro") != false {
		t.Error("hasOption is not exact")
	}
	if value, ok := optionValue("ro,vers=3.1.1,cache=strict", "vers"); value != "3.1.1" || !ok {
		t.Errorf("optionValue = %q, %v", value, ok)
	}
	if _, ok := optionValue("ro,vers=3", "versio"); ok {
		t.Error("optionValue matched a prefix")
	}
	if value, ok := optionValue("ro,noserverino", "ro"); ok || value != "" {
		t.Error("optionValue found a value where there is none")
	}
	if smb3("2.1") || smb3("") || smb3("3.1") || smb3("30") || !smb3("3.1.1") {
		t.Error("smb3 is wrong")
	}
}
