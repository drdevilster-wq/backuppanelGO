package disks

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"strings"
	"testing"
)

const (
	testUUID = "abcd1234-0000-4000-8000-000000000001"
	rootUUID = "abcd1234-0000-4000-8000-000000000002"
)

func quoted(text string) string {
	if text == "" {
		return "null"
	}
	raw, _ := json.Marshal(text)
	return string(raw)
}

// device builds one lsblk JSON node shaped like the real lsblk output.
func device(kind, path string, size int64, fstype, uuid, mounts string, children ...string) string {
	return fmt.Sprintf(`{"name":%q,"path":%q,"type":%q,"size":%d,"fstype":%s,"uuid":%s,"mountpoints":%s,"children":[%s]}`,
		filepath.Base(path), path, kind, size, quoted(fstype), quoted(uuid), mounts, strings.Join(children, ","))
}

func tree(devices ...string) string {
	return `{"blockdevices":[` + strings.Join(devices, ",") + `]}`
}

// systemLVM is the layout of the PBS test VM: swap and root are LVs on sda3.
func systemLVM() string {
	return device("disk", "/dev/sda", 25769803776, "", "", "[null]",
		device("part", "/dev/sda1", 1048576, "", "", "[null]"),
		device("part", "/dev/sda2", 536870912, "vfat", "ABCD-1234", `["/boot/efi"]`),
		device("part", "/dev/sda3", 25224765440, "LVM2_member", "ABCDEF-1234", "[null]",
			device("lvm", "/dev/mapper/pbs-swap", 2030043136, "swap", "abcd1234-1234", `["[SWAP]"]`),
			device("lvm", "/dev/mapper/pbs-root", 23160184832, "ext4", rootUUID, `["/"]`),
		),
	)
}

func ext4Partition(path, uuid, mounts string, children ...string) string {
	return device("part", path, 2146435072, "ext4", uuid, mounts, children...)
}

// ext4Disk is a 2 GiB disk holding exactly one ext4 partition sdb1.
func ext4Disk(mounts string) string {
	return device("disk", "/dev/sdb", 2147483648, "", "", "[null]", ext4Partition("/dev/sdb1", testUUID, mounts))
}

func wantSdb(mount, inFstab string) string {
	return `{"disks":[{"device":"/dev/sdb","partition":"/dev/sdb1","uuid":"` + testUUID +
		`","size_bytes":2146435072,"mountpoint":` + mount + `,"in_fstab":` + inFstab + `}]}`
}

func jsonOf(t *testing.T, value any) string {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("marshal result: %v", err)
	}
	return string(raw)
}

func TestEvaluate(t *testing.T) {
	tests := []struct {
		name    string
		lsblk   string
		stderr  string
		want    string
		wantErr string
	}{
		{
			name: "root on LVM: ancestor excluded, unmounted ext4 disk listed",
			lsblk: tree(systemLVM(), ext4Disk("[null]"),
				device("rom", "/dev/sr0", 1509949440, "iso9660", "2026-04-28", "[null]")),
			want: wantSdb("null", "false"),
		},
		{
			name:  "mounted ext4 disk",
			lsblk: tree(systemLVM(), ext4Disk(`["/mnt/test"]`)),
			want:  wantSdb(`"/mnt/test"`, "false"),
		},
		{
			name:  "several mount points: the disk is not available",
			lsblk: tree(systemLVM(), ext4Disk(`["/mnt/test","/mnt/other"]`)),
			want:  `{"disks":[],"warnings":["/dev/sdb1 is not available: mounted at /mnt/test, /mnt/other"]}`,
		},
		{
			name: "root on a plain partition",
			lsblk: tree(device("disk", "/dev/sda", 32212254720, "", "", "[null]",
				device("part", "/dev/sda1", 27487790694, "ext4", rootUUID, `["/"]`),
				device("part", "/dev/sda2", 4724464026, "swap", "abcd1234-1234", `["[SWAP]"]`),
			), ext4Disk("[null]")),
			want: wantSdb("null", "false"),
		},
		{
			name: "root on LUKS",
			lsblk: tree(device("disk", "/dev/sda", 32212254720, "", "", "[null]",
				device("part", "/dev/sda1", 536870912, "vfat", "ABCD-1234", `["/boot/efi"]`),
				device("part", "/dev/sda2", 31675383808, "crypto_LUKS", "0f1e2d3c", "[null]",
					device("crypt", "/dev/mapper/luks-0f1e2d3c", 31675383808, "ext4", rootUUID, `["/"]`),
				),
			), ext4Disk("[null]")),
			want: wantSdb("null", "false"),
		},
		{
			name:  "root on a whole-disk filesystem",
			lsblk: tree(device("disk", "/dev/sda", 32212254720, "ext4", rootUUID, `["/"]`), ext4Disk("[null]")),
			want:  wantSdb("null", "false"),
		},
		{
			name: "NVMe names",
			lsblk: tree(systemLVM(), device("disk", "/dev/nvme0n1", 500107862016, "", "", "[null]",
				device("part", "/dev/nvme0n1p1", 500107862016, "ext4", testUUID, "[null]"))),
			want: `{"disks":[{"device":"/dev/nvme0n1","partition":"/dev/nvme0n1p1","uuid":"` + testUUID +
				`","size_bytes":500107862016,"mountpoint":null,"in_fstab":false}]}`,
		},
		{
			name: "several partitions",
			lsblk: tree(systemLVM(), device("disk", "/dev/sdb", 2147483648, "", "", "[null]",
				ext4Partition("/dev/sdb1", testUUID, "[null]"), ext4Partition("/dev/sdb2", "0f1e2d3c", "[null]"))),
			want: `{"disks":[]}`,
		},
		{
			name:  "whole-disk ext4 without a partition",
			lsblk: tree(systemLVM(), device("disk", "/dev/sdb", 2147483648, "ext4", testUUID, "[null]")),
			want:  `{"disks":[]}`,
		},
		{
			name: "partition with a dependent device",
			lsblk: tree(systemLVM(), device("disk", "/dev/sdb", 2147483648, "", "", "[null]",
				ext4Partition("/dev/sdb1", testUUID, "[null]",
					device("lvm", "/dev/mapper/vg-lv", 1000000000, "ext4", "0f1e2d3c", "[null]")))),
			want: `{"disks":[]}`,
		},
		{
			name:  "partition without UUID",
			lsblk: tree(systemLVM(), device("disk", "/dev/sdb", 2147483648, "", "", "[null]", ext4Partition("/dev/sdb1", "", "[null]"))),
			want:  `{"disks":[]}`,
		},
		{
			name: "partition without size",
			lsblk: tree(systemLVM(), device("disk", "/dev/sdb", 2147483648, "", "", "[null]",
				device("part", "/dev/sdb1", 0, "ext4", testUUID, "[null]"))),
			want: `{"disks":[]}`,
		},
		{
			name:  "partition path outside its disk",
			lsblk: tree(systemLVM(), device("disk", "/dev/sdb", 2147483648, "", "", "[null]", ext4Partition("/dev/sdc1", testUUID, "[null]"))),
			want:  `{"disks":[]}`,
		},
		{
			name:  "non-disk device with one ext4 partition",
			lsblk: tree(systemLVM(), device("raid1", "/dev/md0", 2147483648, "", "", "[null]", ext4Partition("/dev/md0p1", testUUID, "[null]"))),
			want:  `{"disks":[]}`,
		},
		{
			name:  "disk mounted as /boot is a system disk",
			lsblk: tree(systemLVM(), ext4Disk(`["/boot"]`)),
			want:  `{"disks":[]}`,
		},
		{
			name: "UUID shared with the root filesystem",
			lsblk: tree(device("disk", "/dev/sda", 32212254720, "", "", "[null]",
				device("part", "/dev/sda1", 32212254720, "ext4", testUUID, `["/"]`)), ext4Disk("[null]")),
			want: `{"disks":[],"warnings":["/dev/sdb1 skipped: its filesystem UUID is also used by a system filesystem"]}`,
		},
		{
			name:   "lsblk warning on stderr",
			lsblk:  tree(systemLVM(), ext4Disk("[null]")),
			stderr: "lsblk: /dev/sdd: I/O error\n",
			want:   `{"disks":[{"device":"/dev/sdb","partition":"/dev/sdb1","uuid":"` + testUUID + `","size_bytes":2146435072,"mountpoint":null,"in_fstab":false}],"warnings":["lsblk: /dev/sdd: I/O error"]}`,
		},
		{
			name:    "root filesystem not listed",
			lsblk:   tree(ext4Disk("[null]")),
			wantErr: "system disk is not identified",
		},
		{
			name: "root LV without its physical disk",
			lsblk: tree(device("lvm", "/dev/mapper/pbs-root", 23160184832, "ext4", rootUUID, `["/"]`),
				ext4Disk("[null]")),
			wantErr: "system disk is not identified",
		},
		{
			name:    "empty device list",
			lsblk:   tree(),
			wantErr: "system disk is not identified",
		},
		{
			name:    "truncated output",
			lsblk:   `{"blockdevices":[{"name":"sda"`,
			wantErr: "parse lsblk output",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			result, err := evaluate([]byte(test.lsblk), []byte(test.stderr), nil, nil)
			if test.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), test.wantErr) {
					t.Fatalf("error = %v, want it to contain %q", err, test.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("evaluate: %v", err)
			}
			if got := jsonOf(t, result); got != test.want {
				t.Errorf("result\n got %s\nwant %s", got, test.want)
			}
		})
	}
}

func TestEvaluateUnsuitableFilesystems(t *testing.T) {
	for _, fstype := range []string{"vfat", "swap", "LVM2_member", "ntfs", "crypto_LUKS", "ext3", "iso9660", ""} {
		t.Run("fstype "+fstype, func(t *testing.T) {
			disk := device("disk", "/dev/sdb", 2147483648, "", "", "[null]",
				device("part", "/dev/sdb1", 2146435072, fstype, testUUID, "[null]"))
			result, err := evaluate([]byte(tree(systemLVM(), disk)), nil, nil, nil)
			if err != nil {
				t.Fatalf("evaluate: %v", err)
			}
			if got := jsonOf(t, result); got != `{"disks":[]}` {
				t.Errorf("result = %s, want no disks", got)
			}
		})
	}
}

func TestInFstab(t *testing.T) {
	const entry = " /mnt/test ext4 defaults,nofail 0 2\n"
	tests := []struct {
		name     string
		fstab    string
		fstabErr error
		want     string
		warnings string
	}{
		{name: "no entry", fstab: "", want: "false"},
		{name: "UUID in upper case", fstab: "UUID=ABCD1234-0000-4000-8000-000000000001" + entry, want: "true"},
		{name: "by-uuid path", fstab: "/dev/disk/by-uuid/" + testUUID + entry, want: "true"},
		{name: "device path", fstab: "/dev/sdb1" + entry, want: "true"},
		{name: "tabs and leading spaces", fstab: "  # backup disk\n\tUUID=" + testUUID + "\t/mnt/test\text4\tnofail\t0\t2\n", want: "true"},
		{name: "commented out", fstab: "#UUID=" + testUUID + entry, want: "false"},
		{name: "another disk", fstab: "UUID=00000000-0000-0000-0000-000000000000" + entry, want: "false"},
		{name: "fstab missing", fstabErr: fs.ErrNotExist, want: "null"},
		{name: "fstab unreadable", fstabErr: errors.New("permission denied"), want: "null",
			warnings: `,"warnings":["cannot read /etc/fstab: permission denied"]`},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			result, err := evaluate([]byte(tree(systemLVM(), ext4Disk(`["/mnt/test"]`))), nil, []byte(test.fstab), test.fstabErr)
			if err != nil {
				t.Fatalf("evaluate: %v", err)
			}
			want := strings.TrimSuffix(wantSdb(`"/mnt/test"`, test.want), "}") + test.warnings + "}"
			if got := jsonOf(t, result); got != want {
				t.Errorf("result\n got %s\nwant %s", got, want)
			}
		})
	}
}

func TestParseLsblkSize(t *testing.T) {
	tests := map[string]struct {
		raw     string
		want    Bytes
		wantErr bool
	}{
		"number":        {raw: `{"size":2146435072}`, want: 2146435072},
		"quoted number": {raw: `{"size":"2146435072"}`, want: 2146435072},
		"null":          {raw: `{"size":null}`, want: 0},
		"absent":        {raw: `{}`, want: 0},
		"human string":  {raw: `{"size":"2G"}`, wantErr: true},
	}
	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			var node BlockDevice
			err := json.Unmarshal([]byte(test.raw), &node)
			if test.wantErr {
				if err == nil {
					t.Fatalf("size %s: no error", test.raw)
				}
				return
			}
			if err != nil {
				t.Fatalf("size %s: %v", test.raw, err)
			}
			if node.Size != test.want {
				t.Errorf("size = %d, want %d", node.Size, test.want)
			}
		})
	}
}

func TestFstabDevices(t *testing.T) {
	raw := "# comment\n\n  \tUUID=abc /mnt/a ext4 defaults 0 2\n/dev/sdb1 /mnt/b ext4 nofail 0 0\n   #indented comment\n"
	got := fstabDevices([]byte(raw))
	want := []string{"UUID=abc", "/dev/sdb1"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("devices = %q, want %q", got, want)
	}
}

// evaluateChecked fails the test instead of the whole test binary when
// evaluate panics.
func evaluateChecked(t *testing.T, lsblk string) (result Result, err error) {
	t.Helper()
	defer func() {
		if recovered := recover(); recovered != nil {
			t.Fatalf("evaluate panicked: %v", recovered)
		}
	}()
	return evaluate([]byte(lsblk), nil, nil, nil)
}

func TestNullDeviceIsParseError(t *testing.T) {
	tests := []struct{ name, lsblk string }{
		{"null at the top level", `{"blockdevices":[` + systemLVM() + `,null]}`},
		{"null among children", tree(systemLVM(), device("disk", "/dev/sdb", 2147483648, "", "", "[null]",
			ext4Partition("/dev/sdb1", testUUID, "[null]"), "null"))},
		{"null among grandchildren", tree(device("disk", "/dev/sda", 32212254720, "", "", "[null]",
			device("part", "/dev/sda3", 32212254720, "LVM2_member", "ABCDEF", "[null]",
				device("lvm", "/dev/mapper/pbs-root", 32212254720, "ext4", rootUUID, `["/"]`), "null")))},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if _, err := evaluateChecked(t, test.lsblk); err == nil || !strings.Contains(err.Error(), "parse lsblk output") {
				t.Errorf("error = %v, want a parse error", err)
			}
		})
	}
}

func TestSameUUIDOnDifferentPartitions(t *testing.T) {
	other := func(uuid string) string {
		return device("disk", "/dev/sdc", 2147483648, "", "", "[null]", ext4Partition("/dev/sdc1", uuid, "[null]"))
	}
	tests := []struct {
		name, lsblk, want string
	}{
		{
			name:  "both excluded, conflict reported",
			lsblk: tree(systemLVM(), ext4Disk("[null]"), other(testUUID)),
			want:  `{"disks":[],"conflicts":[{"uuid":"` + testUUID + `","partitions":["/dev/sdb1","/dev/sdc1"]}]}`,
		},
		{
			name:  "partitions follow the lsblk order",
			lsblk: tree(systemLVM(), other(testUUID), ext4Disk("[null]")),
			want:  `{"disks":[],"conflicts":[{"uuid":"` + testUUID + `","partitions":["/dev/sdc1","/dev/sdb1"]}]}`,
		},
		{
			name:  "different UUIDs are both listed",
			lsblk: tree(systemLVM(), ext4Disk("[null]"), other("0f1e2d3c-0000-0000-0000-000000000000")),
			want: strings.TrimSuffix(wantSdb("null", "false"), "]}") + `,{"device":"/dev/sdc","partition":"/dev/sdc1",` +
				`"uuid":"0f1e2d3c-0000-0000-0000-000000000000","size_bytes":2146435072,"mountpoint":null,"in_fstab":false}]}`,
		},
		{
			name:  "the same device listed twice is not a conflict",
			lsblk: tree(systemLVM(), ext4Disk(`["/mnt/a"]`), ext4Disk(`["/mnt/a"]`)),
			want:  wantSdb(`"/mnt/a"`, "false"),
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			result, err := evaluateChecked(t, test.lsblk)
			if err != nil {
				t.Fatalf("evaluate: %v", err)
			}
			if got := jsonOf(t, result); got != test.want {
				t.Errorf("result\n got %s\nwant %s", got, test.want)
			}
		})
	}
}

func TestMountPointAvailability(t *testing.T) {
	tests := []struct {
		name, mounts, point string
	}{
		{name: "separate disk mounted at /var", mounts: `["/var"]`},
		{name: "mounted outside /mnt", mounts: `["/srv/data"]`},
		{name: "second mount point outside /mnt", mounts: `["/mnt/test","/srv/data"]`},
		{name: "outside /mnt listed first", mounts: `["/srv/data","/mnt/test"]`},
		{name: "bind mount under another /mnt name", mounts: `["/mnt/a","/mnt/b"]`},
		{name: "deeper than /mnt/<name>", mounts: `["/mnt/a/b"]`},
		{name: "/mnt itself", mounts: `["/mnt"]`},
		{name: "not mounted", mounts: "[null]", point: "null"},
		{name: "/mnt/<name>", mounts: `["/mnt/test"]`, point: `"/mnt/test"`},
		{name: "trailing slash", mounts: `["/mnt/test/"]`, point: `"/mnt/test"`},
		{name: "the same point twice", mounts: `["/mnt/test","/mnt/test"]`, point: `"/mnt/test"`},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			result, err := evaluateChecked(t, tree(systemLVM(), ext4Disk(test.mounts)))
			if err != nil {
				t.Fatalf("evaluate: %v", err)
			}
			want := wantSdb(test.point, "false")
			if test.point == "" {
				want = `{"disks":[],"warnings":["/dev/sdb1 is not available: mounted at ` +
					mountList(test.mounts) + `"]}`
			}
			if got := jsonOf(t, result); got != want {
				t.Errorf("result\n got %s\nwant %s", got, want)
			}
		})
	}
}

// mountList turns `["/mnt/a","/mnt/b"]` into `/mnt/a, /mnt/b`.
func mountList(mounts string) string {
	parts := strings.Split(strings.Trim(mounts, "[]"), ",")
	for i, part := range parts {
		parts[i] = strings.Trim(part, `"`)
	}
	return strings.Join(parts, ", ")
}

func TestPartitionNameMustFollowItsDisk(t *testing.T) {
	tests := []struct {
		name, disk, partition string
		listed                bool
	}{
		{name: "sdbad1 is not a partition of sdb", disk: "/dev/sdb", partition: "/dev/sdbad1"},
		{name: "sdbp1 is not a partition of sdb", disk: "/dev/sdb", partition: "/dev/sdbp1"},
		{name: "nvme0n11 is another disk, not a partition of nvme0n1", disk: "/dev/nvme0n1", partition: "/dev/nvme0n11"},
		{name: "sdb1 is a partition of sdb", disk: "/dev/sdb", partition: "/dev/sdb1", listed: true},
		{name: "nvme0n1p1 is a partition of nvme0n1", disk: "/dev/nvme0n1", partition: "/dev/nvme0n1p1", listed: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			lsblk := tree(systemLVM(), device("disk", test.disk, 2147483648, "", "", "[null]",
				device("part", test.partition, 2146435072, "ext4", testUUID, "[null]")))
			result, err := evaluateChecked(t, lsblk)
			if err != nil {
				t.Fatalf("evaluate: %v", err)
			}
			want := `{"disks":[]}`
			if test.listed {
				want = `{"disks":[{"device":"` + test.disk + `","partition":"` + test.partition + `","uuid":"` + testUUID +
					`","size_bytes":2146435072,"mountpoint":null,"in_fstab":false}]}`
			}
			if got := jsonOf(t, result); got != want {
				t.Errorf("result\n got %s\nwant %s", got, want)
			}
		})
	}
}

func TestEverySystemChainMustReachADisk(t *testing.T) {
	strayRoot := device("lvm", "/dev/mapper/pbs-root", 23160184832, "ext4", rootUUID, `["/"]`)
	straySwap := device("lvm", "/dev/mapper/pbs-swap", 2030043136, "swap", "abcd1234-1234", `["[SWAP]"]`)
	tests := []struct{ name, lsblk string }{
		{"stray root LV before the system disk", tree(strayRoot, systemLVM(), ext4Disk("[null]"))},
		{"stray root LV after the system disk", tree(systemLVM(), ext4Disk("[null]"), strayRoot)},
		{"stray swap LV", tree(systemLVM(), straySwap, ext4Disk("[null]"))},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if _, err := evaluateChecked(t, test.lsblk); err == nil || !strings.Contains(err.Error(), "system disk is not identified") {
				t.Errorf("error = %v, want the system disk to be unidentified", err)
			}
		})
	}
}

func TestRootLVOnSeveralPhysicalVolumes(t *testing.T) {
	root := device("lvm", "/dev/mapper/pbs-root", 23160184832, "ext4", rootUUID, `["/"]`)
	lsblk := tree(
		device("disk", "/dev/sda", 25769803776, "", "", "[null]",
			device("part", "/dev/sda2", 25224765440, "LVM2_member", "ABCDEF", "[null]",
				device("lvm", "/dev/mapper/pbs-swap", 2030043136, "swap", "abcd1234-1234", `["[SWAP]"]`),
				root)),
		device("disk", "/dev/sdb", 2147483648, "", "", "[null]",
			device("part", "/dev/sdb1", 2146435072, "LVM2_member", "9c8b7a6d", "[null]", root)),
		device("disk", "/dev/sdc", 2147483648, "", "", "[null]", ext4Partition("/dev/sdc1", testUUID, "[null]")),
	)
	result, err := evaluateChecked(t, lsblk)
	if err != nil {
		t.Fatalf("evaluate: %v", err)
	}
	want := `{"disks":[{"device":"/dev/sdc","partition":"/dev/sdc1","uuid":"` + testUUID +
		`","size_bytes":2146435072,"mountpoint":null,"in_fstab":false}]}`
	if got := jsonOf(t, result); got != want {
		t.Errorf("result\n got %s\nwant %s", got, want)
	}
}

func TestIsPartitionOf(t *testing.T) {
	tests := []struct {
		disk, partition string
		want            bool
	}{
		{disk: "sdb", partition: "sdb1", want: true},
		{disk: "sdb", partition: "sdb12", want: true},
		{disk: "sdb", partition: "sdbad1"},
		{disk: "sdb", partition: "sdbp1"},
		{disk: "sdb", partition: "sdb0"},
		{disk: "sdb", partition: "sdb01"},
		{disk: "sdb", partition: "sdb1x"},
		{disk: "sdb", partition: "sdb"},
		{disk: "sdb", partition: ""},
		{disk: "", partition: "sdb1"},
		{disk: "sda", partition: "sdb1"},
		{disk: "nvme0n1", partition: "nvme0n1p1", want: true},
		{disk: "nvme0n1", partition: "nvme0n1p12", want: true},
		{disk: "nvme0n1", partition: "nvme0n11"},
		{disk: "nvme0n1", partition: "nvme0n1p"},
		{disk: "mmcblk0", partition: "mmcblk0p1", want: true},
		{disk: "vda", partition: "vda1", want: true},
	}
	for _, test := range tests {
		if got := isPartitionOf(test.disk, test.partition); got != test.want {
			t.Errorf("isPartitionOf(%q, %q) = %v, want %v", test.disk, test.partition, got, test.want)
		}
	}
}

// withPath changes only the path field of the device that has old.
func withPath(node, old, replacement string) string {
	return strings.Replace(node, `"path":"`+old+`"`, `"path":"`+replacement+`"`, 1)
}

func TestUUIDIndexedBeforeFilters(t *testing.T) {
	tests := []struct{ name, lsblk, want string }{
		{
			name: "same UUID on an ext4 partition mounted at /var",
			lsblk: tree(systemLVM(), ext4Disk("[null]"), device("disk", "/dev/sdc", 2147483648, "", "", "[null]",
				ext4Partition("/dev/sdc1", testUUID, `["/var"]`))),
			want: `{"disks":[],"conflicts":[{"uuid":"` + testUUID + `","partitions":["/dev/sdb1","/dev/sdc1"]}],` +
				`"warnings":["/dev/sdc1 is not available: mounted at /var"]}`,
		},
		{
			name: "same UUID on a disk with several partitions",
			lsblk: tree(systemLVM(), ext4Disk("[null]"), device("disk", "/dev/sdc", 2147483648, "", "", "[null]",
				device("part", "/dev/sdc1", 1073741824, "vfat", "ABCD-1234", "[null]"),
				ext4Partition("/dev/sdc2", testUUID, "[null]"))),
			want: `{"disks":[],"conflicts":[{"uuid":"` + testUUID + `","partitions":["/dev/sdb1","/dev/sdc2"]}]}`,
		},
		{
			name: "same UUID on a partition of another filesystem type",
			lsblk: tree(systemLVM(), ext4Disk("[null]"), device("disk", "/dev/sdc", 2147483648, "", "", "[null]",
				device("part", "/dev/sdc1", 2146435072, "vfat", testUUID, "[null]"))),
			want: `{"disks":[],"conflicts":[{"uuid":"` + testUUID + `","partitions":["/dev/sdb1","/dev/sdc1"]}]}`,
		},
		{
			name: "same UUID on a partition of the system disk",
			lsblk: tree(device("disk", "/dev/sda", 25769803776, "", "", "[null]",
				ext4Partition("/dev/sda1", rootUUID, `["/"]`),
				ext4Partition("/dev/sda2", testUUID, `["/home"]`)), ext4Disk("[null]")),
			want: `{"disks":[],"conflicts":[{"uuid":"` + testUUID + `","partitions":["/dev/sda2","/dev/sdb1"]}]}`,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			result, err := evaluateChecked(t, test.lsblk)
			if err != nil {
				t.Fatalf("evaluate: %v", err)
			}
			if got := jsonOf(t, result); got != test.want {
				t.Errorf("result\n got %s\nwant %s", got, test.want)
			}
		})
	}
}

func TestDevicePathMustMatchName(t *testing.T) {
	tests := []struct{ name, lsblk string }{
		{"partition path is not /dev/<name>", withPath(ext4Disk("[null]"), "/dev/sdb1", "/dev/sdbad1")},
		{"disk path is not /dev/<name>", withPath(ext4Disk("[null]"), "/dev/sdb", "/dev/sdbx")},
		{"partition without a path", withPath(ext4Disk("[null]"), "/dev/sdb1", "")},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			result, err := evaluateChecked(t, tree(systemLVM(), test.lsblk))
			if err != nil {
				t.Fatalf("evaluate: %v", err)
			}
			if got := jsonOf(t, result); got != `{"disks":[]}` {
				t.Errorf("result = %s, want no disks", got)
			}
		})
	}
}

func TestFullDiskAndAliases(t *testing.T) {
	p := &BlockDevice{Type: "part", Name: "sdb1", Path: "/dev/sdb1", FSType: "ext4", Size: 1 << 30, UUID: testUUID, PartUUID: "abc", Label: "Cold disk", PartLabel: "Backup"}
	d := &BlockDevice{Type: "disk", Name: "sdb", Path: "/dev/sdb", Size: 2 << 30, Children: []*BlockDevice{p}}
	if _, ok := candidate(d, false); ok {
		t.Fatal("partial partition")
	}
	p.Size = d.Size - 2<<20
	if _, ok := candidate(d, false); !ok {
		t.Fatal("alignment")
	}
	for _, spec := range []string{"PARTUUID=ABC", "PARTLABEL=Backup", `LABEL=Cold\040disk`, `UUID="` + testUUID + `"`, "/dev/disk/by-partuuid/abc"} {
		if !hasFstabEntry([]string{spec}, p) {
			t.Fatal(spec)
		}
	}
}
