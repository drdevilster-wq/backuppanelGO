package target

import (
	"strings"
	"testing"
)

func TestParseMountinfo(t *testing.T) {
	raw := []byte("22 1 0:21 / / rw,relatime shared:1 master:3 - ext4 /dev/sda1 rw,errors=remount-ro\n" +
		"31 22 8:17 /sub/dir /mnt/my\\040disk rw shared:1 - ext4 /dev/disk/by-uuid/x rw\n" +
		"\n" +
		"32 22 0:39 / /mnt/\\134odd rw unbindable - cifs //srv/share ro\n")
	mounts, err := parseMountinfo(raw)
	if err != nil {
		t.Fatalf("parse mountinfo: %v", err)
	}
	want := []mountInfo{
		{ID: "22", Device: "0:21", Root: "/", Point: "/", Options: "rw,relatime", FSType: "ext4", Source: "/dev/sda1", Super: "rw,errors=remount-ro"},
		{ID: "31", Device: "8:17", Root: "/sub/dir", Point: "/mnt/my disk", Options: "rw", FSType: "ext4", Source: "/dev/disk/by-uuid/x", Super: "rw"},
		{ID: "32", Device: "0:39", Root: "/", Point: `/mnt/\odd`, Options: "rw", FSType: "cifs", Source: "//srv/share", Super: "ro"},
	}
	if len(mounts) != len(want) {
		t.Fatalf("%d mounts, want %d", len(mounts), len(want))
	}
	for i := range want {
		if mounts[i] != want[i] {
			t.Errorf("mount %d = %+v, want %+v", i, mounts[i], want[i])
		}
	}
	if empty, err := parseMountinfo(nil); err != nil || len(empty) != 0 {
		t.Errorf("empty table = %v, %v; want none and no error", empty, err)
	}
}

func TestParseMountinfoRejectsMalformedLines(t *testing.T) {
	lines := []string{
		"no source",
		"22 1 0:21 / / rw - ext4",
		"22 1 0:21 / / rw ext4 /dev/sda1 rw",
		"22 x 0:21 / / rw - ext4 /dev/sda1 rw",
		"22 1 sda1 / / rw - ext4 /dev/sda1 rw",
		"22 1 8 / / rw - ext4 /dev/sda1 rw",
	}
	for _, line := range lines {
		t.Run(line, func(t *testing.T) {
			if _, err := parseMountinfo([]byte("22 1 0:21 / / rw - ext4 /dev/sda1 rw\n" + line + "\n")); err == nil || !strings.Contains(err.Error(), "line 2: malformed line") {
				t.Errorf("error = %v, want a malformed line 2", err)
			}
		})
	}
}

func TestParseDatastores(t *testing.T) {
	raw := []byte("# comment\n\ndatastore: hot\n\tpath /mnt/hot/PBS_ALL\n\tcomment main store\n\tkeep-daily 7\n" +
		"\ndatastore: cold\n    path /mnt/cold/My Store\n")
	stores, err := parseDatastores(raw)
	if err != nil {
		t.Fatalf("parse datastores: %v", err)
	}
	want := []pbsDatastore{{Name: "hot", Path: "/mnt/hot/PBS_ALL"}, {Name: "cold", Path: "/mnt/cold/My Store"}}
	if len(stores) != len(want) {
		t.Fatalf("%d datastores, want %d", len(stores), len(want))
	}
	for i := range want {
		if stores[i] != want[i] {
			t.Errorf("datastore %d = %+v, want %+v", i, stores[i], want[i])
		}
	}
	for _, empty := range []string{"", "\n", "# nothing\n\n"} {
		if stores, err := parseDatastores([]byte(empty)); err != nil || len(stores) != 0 {
			t.Errorf("%q = %v, %v; want no datastores and no error", empty, stores, err)
		}
	}
}

func TestParseDatastoresRejectsInvalidFiles(t *testing.T) {
	tests := []struct{ name, raw, want string }{
		{"property before a section", "\tpath /mnt/x\n", `property "path" before any datastore section`},
		{"line outside a section", "path /mnt/x\n", "is not a new datastore section"},
		{"other section type", "vm: 100\n", "is not a new datastore section"},
		{"section without a name", "datastore:\n", "is not a new datastore section"},
		{"datastore without a path", "datastore: hot\n", `datastore "hot" has no path`},
		{"relative path", "datastore: hot\n\tpath mnt/hot\n", `datastore "hot" has no strict path`},
		{"empty path", "datastore: hot\n\tpath\n", `datastore "hot" has no strict path`},
		{"two paths", "datastore: hot\n\tpath /a\n\tpath /b\n", `datastore "hot" has two paths`},
		{"repeated name", "datastore: hot\n\tpath /a\n\ndatastore: hot\n\tpath /b\n", "line 4"},
		{"parent component in the path", "datastore: one\n path /alias/../safe\n", `datastore "one" has no strict path`},
		{"current directory component in the path", "datastore: one\n\tpath /mnt/./hot\n", `datastore "one" has no strict path`},
		{"empty component in the path", "datastore: one\n\tpath /mnt//hot\n", `datastore "one" has no strict path`},
		{"trailing slash", "datastore: one\n\tpath /mnt/hot/\n", `datastore "one" has no strict path`},
		{"control character in the path", "datastore: one\n\tpath /mnt/hot\tx\n", `datastore "one" has no strict path`},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := parseDatastores([]byte(test.raw))
			wantError(t, err, test.want)
		})
	}
}

func TestDeviceNumber(t *testing.T) {
	// makedev is the encoding of dev_t that glibc uses.
	makedev := func(major, minor uint64) uint64 {
		return (major&0xfff)<<8 | minor&0xff | (minor&^0xff)<<12 | (major&^0xfff)<<32
	}
	for _, number := range [][2]uint64{{8, 17}, {259, 1}, {253, 300}, {0, 0}, {1, 0}, {65535, 1048575}} {
		dev := makedev(number[0], number[1])
		if deviceMajor(dev) != number[0] || deviceMinor(dev) != number[1] {
			t.Errorf("device %d:%d decodes as %d:%d", number[0], number[1], deviceMajor(dev), deviceMinor(dev))
		}
	}
}
