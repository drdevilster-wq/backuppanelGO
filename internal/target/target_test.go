package target

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/drdevilster-wq/backuppanelGO/internal/disks"
)

const hotUUID = "abcd1234-0000-4000-8000-000000000001"

// fakeFS is a small directory tree: directories with their entries, symbolic
// links and regular files.
type fakeFS struct {
	dirs  map[string][]string
	links map[string]bool
	files map[string]bool
}

func (f *fakeFS) Lstat(name string) (entry, error) {
	switch {
	case f.links[name]:
		return fakeEntry{symlink: true}, nil
	case f.files[name]:
		return fakeEntry{}, nil
	}
	if _, ok := f.dirs[name]; ok {
		return fakeEntry{directory: true}, nil
	}
	return nil, &fs.PathError{Op: "lstat", Path: name, Err: fs.ErrNotExist}
}

func (f *fakeFS) Entries(name string) ([]string, error) {
	names, ok := f.dirs[name]
	if !ok {
		return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrNotExist}
	}
	return append([]string(nil), names...), nil
}

func (f *fakeFS) link(name string) { f.links[name] = true }
func (f *fakeFS) file(name string) { f.files[name] = true }

// target creates the target directory with entries; it did not exist before.
func (f *fakeFS) target(names ...string) {
	f.dirs["/mnt/hot"] = append(f.dirs["/mnt/hot"], "git")
	f.dirs["/mnt/hot/git"] = names
}

type fakeEntry struct{ directory, symlink bool }

func (e fakeEntry) IsDir() bool     { return e.directory }
func (e fakeEntry) IsSymlink() bool { return e.symlink }

// failingFS denies every request, unreadableFS only the listing of entries.
type failingFS struct{ err error }

func (f failingFS) Lstat(string) (entry, error)      { return nil, f.err }
func (f failingFS) Entries(string) ([]string, error) { return nil, f.err }

type unreadableFS struct{ *fakeFS }

func (u unreadableFS) Entries(string) ([]string, error) { return nil, errors.New("permission denied") }

// brokenFS refuses Lstat only for the given names; the rest is served by the
// embedded tree.
type brokenFS struct {
	*fakeFS
	broken map[string]error
}

func (b brokenFS) Lstat(name string) (entry, error) {
	if err, hit := b.broken[name]; hit {
		return nil, &fs.PathError{Op: "lstat", Path: name, Err: err}
	}
	return b.fakeFS.Lstat(name)
}

// unreadableEntriesFS refuses the listing only of the given directory.
type unreadableEntriesFS struct {
	*fakeFS
	directory string
}

func (u unreadableEntriesFS) Entries(name string) ([]string, error) {
	if name == u.directory {
		return nil, errors.New("permission denied")
	}
	return u.fakeFS.Entries(name)
}

func mountLine(id, parent, device, root, point, fstype, source string) string {
	return strings.Join([]string{id, parent, device, root, point, "rw,relatime", "shared:1", "-", fstype, source, "rw"}, " ")
}

const (
	rootLine = "25 1 253:1 / / rw,relatime shared:1 - ext4 /dev/mapper/pbs-root rw"
	hotLine  = "36 25 8:17 / /mnt/hot rw,relatime shared:1 - ext4 /dev/sdb1 rw"
)

func mustMounts(t *testing.T, lines ...string) []mountInfo {
	t.Helper()
	mounts, err := parseMountinfo([]byte(strings.Join(lines, "\n") + "\n"))
	if err != nil {
		t.Fatalf("parse mountinfo: %v", err)
	}
	return mounts
}

func pointer[T any](value T) *T { return &value }

func tree(src *sources) *fakeFS { return src.fs.(*fakeFS) }

// stand is the HOT disk of ARCHITECTURE.md section 1: PBS and three jobs
// share it, and the new job wants /mnt/hot/git.
func stand(t *testing.T) sources {
	t.Helper()
	return sources{
		disks: disks.Result{Disks: []disks.Disk{{
			Device: "/dev/sdb", Partition: "/dev/sdb1", UUID: hotUUID, SizeBytes: 6000000000000,
			MountPoint: pointer("/mnt/hot"), InFstab: pointer(true),
		}}},
		mounts:     mustMounts(t, rootLine, hotLine),
		datastores: []pbsDatastore{{Name: "hot", Path: "/mnt/hot/PBS_ALL"}},
		fs: &fakeFS{
			dirs:  map[string][]string{"/mnt": {"hot"}, "/mnt/hot": {"PBS_ALL", "buhsrv", "git-old"}},
			links: map[string]bool{},
			files: map[string]bool{},
		},
		deviceID: func(partition string) (string, error) {
			if partition != "/dev/sdb1" {
				return "", errors.New("unexpected partition " + partition)
			}
			return "8:17", nil
		},
		stat: func(name string) (devID, error) {
			if name != "/mnt/hot" {
				return devID{}, errors.New("unexpected directory " + name)
			}
			return devID{8, 17}, nil
		},
	}
}

func standRequest() Request {
	return Request{Path: "/mnt/hot/git", UUID: hotUUID, OtherJobs: []string{"/mnt/hot/git-old", "/mnt/hot/buhsrv"}}
}

func TestEvaluate(t *testing.T) {
	tests := []struct {
		name       string
		change     func(t *testing.T, src *sources, req *Request)
		wantSafe   bool
		wantReason string // contained in the reasons when not safe
		wantCount  int    // exact number of reasons when set
		wantErr    string
	}{
		{name: "new target next to a PBS datastore and other jobs", wantSafe: true},
		{name: "existing empty target directory", wantSafe: true,
			change: func(_ *testing.T, src *sources, _ *Request) { tree(src).target() }},
		{name: "existing target with files", wantSafe: true,
			change: func(_ *testing.T, src *sources, _ *Request) { tree(src).target("2026-02-15_0300", "README.md") }},
		{name: "UUID in another letter case", wantSafe: true,
			change: func(_ *testing.T, _ *sources, req *Request) { req.UUID = strings.ToUpper(hotUUID) }},
		{name: "git and git-old do not intersect", wantSafe: true,
			change: func(_ *testing.T, _ *sources, req *Request) {
				req.OtherJobs = []string{"/mnt/hot/git-old", "/mnt/hot/git.bak"}
			}},
		{name: "lookalike names are no datastore signs", wantSafe: true,
			change: func(_ *testing.T, src *sources, _ *Request) {
				tree(src).target("vm-old", ".chunks.bak", "backups of ct")
			}},
		{name: "disk name with a space", wantSafe: true, change: func(t *testing.T, src *sources, req *Request) {
			src.mounts = mustMounts(t, rootLine, mountLine("36", "25", "8:17", "/", `/mnt/my\040disk`, "ext4", "/dev/sdb1"))
			src.disks.Disks[0].MountPoint = pointer("/mnt/my disk")
			src.datastores = []pbsDatastore{{Name: "hot", Path: "/mnt/my disk/PBS_ALL"}}
			tree(src).dirs = map[string][]string{"/mnt": {"my disk"}, "/mnt/my disk": {"PBS_ALL", "git"}}
			req.Path, req.OtherJobs = "/mnt/my disk/git", []string{"/mnt/my disk/git-old"}
			src.stat = func(string) (devID, error) { return devID{8, 17}, nil }
		}},

		{name: "/mnt is a symbolic link", wantReason: "/mnt is a symbolic link",
			change: func(_ *testing.T, src *sources, _ *Request) { tree(src).link("/mnt") }},
		{name: "mount point is a symbolic link", wantReason: "/mnt/hot is a symbolic link",
			change: func(_ *testing.T, src *sources, _ *Request) { tree(src).link("/mnt/hot") }},
		{name: "target is a symbolic link", wantReason: "/mnt/hot/git is a symbolic link",
			change: func(_ *testing.T, src *sources, _ *Request) { tree(src).link("/mnt/hot/git") }},
		{name: "target is a regular file", wantReason: "/mnt/hot/git is not a directory",
			change: func(_ *testing.T, src *sources, _ *Request) { tree(src).file("/mnt/hot/git") }},
		{name: "mount point is a regular file", wantReason: "/mnt/hot is not a directory",
			change: func(_ *testing.T, src *sources, _ *Request) { tree(src).file("/mnt/hot") }},

		{name: "disk with the UUID is not listed", wantReason: "no available disk has UUID " + hotUUID,
			change: func(_ *testing.T, src *sources, _ *Request) { src.disks = disks.Result{Disks: []disks.Disk{}} }},
		{name: "UUID is in conflict", wantReason: "UUID " + hotUUID + " is carried by /dev/sdb1, /dev/sdc1",
			change: func(_ *testing.T, src *sources, _ *Request) {
				src.disks = disks.Result{Conflicts: []disks.Conflict{{UUID: hotUUID, Partitions: []string{"/dev/sdb1", "/dev/sdc1"}}}}
			}},
		{name: "disk is not mounted", wantReason: "is not mounted at /mnt/hot: it is not mounted",
			change: func(_ *testing.T, src *sources, _ *Request) { src.disks.Disks[0].MountPoint = nil }},
		{name: "disk is mounted elsewhere", wantReason: "is not mounted at /mnt/hot: it is mounted at /mnt/other",
			change: func(_ *testing.T, src *sources, _ *Request) { src.disks.Disks[0].MountPoint = pointer("/mnt/other") }},

		{name: "nothing is mounted at the mount point", wantReason: "/mnt/hot is not a mount point: a copy would land on the system filesystem",
			change: func(t *testing.T, src *sources, _ *Request) { src.mounts = mustMounts(t, rootLine) }},
		{name: "mount point is overmounted", wantReason: "2 filesystems are mounted at /mnt/hot",
			change: func(t *testing.T, src *sources, _ *Request) {
				src.mounts = mustMounts(t, rootLine, hotLine, mountLine("37", "25", "8:33", "/", "/mnt/hot", "ext4", "/dev/sdc1"))
			}},
		{name: "xfs instead of ext4", wantReason: "/mnt/hot is mounted as xfs, not as ext4",
			change: func(t *testing.T, src *sources, _ *Request) {
				src.mounts = mustMounts(t, rootLine, mountLine("36", "25", "8:17", "/", "/mnt/hot", "xfs", "/dev/sdb1"))
			}},
		{name: "bind mount of a subdirectory", wantReason: "/mnt/hot is a bind mount of /backup of its device",
			change: func(t *testing.T, src *sources, _ *Request) {
				src.mounts = mustMounts(t, rootLine, mountLine("36", "25", "8:17", "/backup", "/mnt/hot", "ext4", "/dev/sdb1"))
			}},
		{name: "device is also mounted elsewhere", wantReason: "the device of /mnt/hot is also mounted at /mnt/hot-copy: a bind mount",
			change: func(t *testing.T, src *sources, _ *Request) {
				src.mounts = mustMounts(t, rootLine, hotLine, mountLine("37", "25", "8:17", "/", "/mnt/hot-copy", "ext4", "/dev/sdb1"))
			}},
		{name: "another filesystem is mounted at the target", wantReason: "/mnt/hot/git is mounted inside /mnt/hot",
			change: func(t *testing.T, src *sources, _ *Request) {
				src.mounts = mustMounts(t, rootLine, hotLine, mountLine("37", "25", "8:49", "/", "/mnt/hot/git", "ext4", "/dev/sdc1"))
			}},
		{name: "another filesystem is mounted below the target", wantReason: "/mnt/hot/git/sub is mounted inside /mnt/hot",
			change: func(t *testing.T, src *sources, _ *Request) {
				src.mounts = mustMounts(t, rootLine, hotLine, mountLine("37", "25", "0:39", "/", "/mnt/hot/git/sub", "tmpfs", "tmpfs"))
			}},
		{name: "another filesystem is mounted next to the target", wantReason: "/mnt/hot/other is mounted inside /mnt/hot",
			change: func(t *testing.T, src *sources, _ *Request) {
				src.mounts = mustMounts(t, rootLine, hotLine, mountLine("37", "25", "0:39", "/", "/mnt/hot/other", "tmpfs", "tmpfs"))
			}},

		{name: "device node is another device", wantReason: "/dev/sdb1 is device 8:33, but /mnt/hot is device 8:17",
			change: func(_ *testing.T, src *sources, _ *Request) {
				src.deviceID = func(string) (string, error) { return "8:33", nil }
			}},
		{name: "device node is not a block device", wantErr: "is not a block device",
			change: func(_ *testing.T, src *sources, _ *Request) {
				src.deviceID = func(partition string) (string, error) { return "", errors.New(partition + " is not a block device") }
			}},

		{name: "another job has the same path", wantReason: "the target intersects the path /mnt/hot/git of another job",
			change: func(_ *testing.T, _ *sources, req *Request) { req.OtherJobs = []string{"/mnt/hot/git"} }},
		{name: "another job lies above", wantReason: "the target intersects the path /mnt/hot of another job",
			change: func(_ *testing.T, _ *sources, req *Request) { req.OtherJobs = []string{"/mnt/hot"} }},
		{name: "another job lies below", wantReason: "the target intersects the path /mnt/hot/git/sub of another job",
			change: func(_ *testing.T, _ *sources, req *Request) { req.OtherJobs = []string{"/mnt/hot/git/sub"} }},
		{name: "path of another job is relative", wantReason: `the path "hot/git" of another job is not a strict path`,
			change: func(_ *testing.T, _ *sources, req *Request) { req.OtherJobs = []string{"hot/git"} }},
		{name: "target is a PBS datastore", wantReason: `the target intersects the PBS datastore "hot" at /mnt/hot/git`,
			change: func(_ *testing.T, src *sources, _ *Request) {
				src.datastores = []pbsDatastore{{Name: "hot", Path: "/mnt/hot/git"}}
			}},
		{name: "PBS datastore lies above", wantReason: `the target intersects the PBS datastore "hot" at /mnt/hot`,
			change: func(_ *testing.T, src *sources, _ *Request) {
				src.datastores = []pbsDatastore{{Name: "hot", Path: "/mnt/hot"}}
			}},
		{name: "PBS datastore lies below", wantReason: `the target intersects the PBS datastore "hot" at /mnt/hot/git/pbs`,
			change: func(_ *testing.T, src *sources, _ *Request) {
				src.datastores = []pbsDatastore{{Name: "hot", Path: "/mnt/hot/git/pbs"}}
			}},
		{name: "target contains .chunks", wantReason: "/mnt/hot/git contains .chunks, vm: it is a PBS datastore",
			change: func(_ *testing.T, src *sources, _ *Request) { tree(src).target("vm", ".chunks") }},
		{name: "target contains vm", wantReason: "/mnt/hot/git contains vm: it may be a PBS datastore, manual check required",
			change: func(_ *testing.T, src *sources, _ *Request) { tree(src).target("vm") }},
		{name: "target contains ns and ct", wantReason: "/mnt/hot/git contains ct, ns: it may be a PBS datastore",
			change: func(_ *testing.T, src *sources, _ *Request) { tree(src).target("ct", "ns") }},
		{name: "every reason is reported", wantCount: 2, wantReason: "of another job",
			change: func(_ *testing.T, src *sources, req *Request) {
				req.OtherJobs = []string{"/mnt/hot/git"}
				src.datastores = []pbsDatastore{{Name: "hot", Path: "/mnt/hot/git/pbs"}}
			}},

		{name: "a component cannot be inspected", wantErr: "cannot inspect /mnt",
			change: func(_ *testing.T, src *sources, _ *Request) { src.fs = failingFS{err: errors.New("permission denied")} }},
		{name: "target directory cannot be read", wantErr: "cannot read /mnt/hot:",
			change: func(_ *testing.T, src *sources, _ *Request) {
				tree(src).target("vm")
				src.fs = unreadableFS{tree(src)}
			}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			src := stand(t)
			req := standRequest()
			if test.change != nil {
				test.change(t, &src, &req)
			}
			report, err := evaluate(req, src)
			if test.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), test.wantErr) {
					t.Fatalf("error = %v, want it to contain %q", err, test.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("evaluate: %v", err)
			}
			if report.Safe != test.wantSafe {
				t.Fatalf("Safe = %v, want %v; reasons %q", report.Safe, test.wantSafe, report.Reasons)
			}
			if report.Safe && len(report.Reasons) != 0 || !report.Safe && len(report.Reasons) == 0 {
				t.Errorf("reasons %q do not go with safe = %v", report.Reasons, report.Safe)
			}
			joined := strings.Join(report.Reasons, "\n")
			if test.wantReason != "" && !strings.Contains(joined, test.wantReason) {
				t.Errorf("reasons %q, want one to contain %q", report.Reasons, test.wantReason)
			}
			if test.wantCount > 0 && len(report.Reasons) != test.wantCount {
				t.Errorf("%d reasons %q, want %d", len(report.Reasons), report.Reasons, test.wantCount)
			}
		})
	}
}

func TestTargetPathShape(t *testing.T) {
	shapes := []struct{ name, path string }{
		{"disk root without a target", "/mnt/hot"},
		{"/mnt alone", "/mnt/"},
		{"target deeper than one level", "/mnt/hot/git/sub"},
		{"relative path", "mnt/hot/git"},
		{"parent component", "/mnt/hot/../hot/git"},
		{"current directory component", "/mnt/hot/./git"},
		{"trailing slash", "/mnt/hot/git/"},
		{"double slash", "//mnt/hot/git"},
		{"outside /mnt", "/srv/hot/git"},
		{"control character", "/mnt/hot/gi\tt"},
	}
	for _, shape := range shapes {
		t.Run(shape.name, func(t *testing.T) {
			req := standRequest()
			req.Path = shape.path
			report, err := evaluate(req, stand(t))
			if err != nil {
				t.Fatalf("evaluate: %v", err)
			}
			const want = "is not a strict /mnt/<disk>/<target> path"
			if report.Safe || !strings.Contains(strings.Join(report.Reasons, " "), want) {
				t.Errorf("safe = %v, reasons %q; want %q", report.Safe, report.Reasons, want)
			}
		})
	}
}

func TestCheckReadsHostSources(t *testing.T) {
	dir := t.TempDir()
	mountsFile := filepath.Join(dir, "mountinfo")
	configFile := filepath.Join(dir, "datastore.cfg")
	if err := os.WriteFile(mountsFile, []byte(rootLine+"\n"+hotLine+"\n"), 0o600); err != nil {
		t.Fatalf("write mountinfo: %v", err)
	}
	host := func() sources {
		src := stand(t)
		src.mountInfoPath, src.pbsConfigPath = mountsFile, configFile
		return src
	}

	t.Run("complete host state", func(t *testing.T) {
		content := "datastore: hot\n\tpath /mnt/hot/PBS_ALL\n\tcomment main store\n\tkeep-daily 7\n"
		if err := os.WriteFile(configFile, []byte(content), 0o600); err != nil {
			t.Fatalf("write datastore.cfg: %v", err)
		}
		report, err := check(standRequest(), host())
		if err != nil {
			t.Fatalf("check: %v", err)
		}
		if !report.Safe {
			t.Errorf("safe = false, reasons %q", report.Reasons)
		}
	})
	t.Run("PBS configuration absent", func(t *testing.T) {
		os.Remove(configFile)
		_, err := check(standRequest(), host())
		wantError(t, err, "PBS configuration is absent")
	})
	t.Run("PBS configuration invalid", func(t *testing.T) {
		os.WriteFile(configFile, []byte("\tpath /mnt/hot\n"), 0o600)
		_, err := check(standRequest(), host())
		wantError(t, err, "invalid PBS configuration")
	})
	t.Run("PBS configuration unreadable", func(t *testing.T) {
		src := host()
		src.pbsConfigPath = dir
		_, err := check(standRequest(), src)
		wantError(t, err, "cannot read")
	})
	t.Run("mount table absent", func(t *testing.T) {
		os.WriteFile(configFile, []byte("datastore: hot\n\tpath /mnt/hot/PBS_ALL\n"), 0o600)
		src := host()
		src.mountInfoPath = filepath.Join(dir, "missing")
		_, err := check(standRequest(), src)
		wantError(t, err, "cannot read")
	})
	t.Run("mount table invalid", func(t *testing.T) {
		broken := filepath.Join(dir, "broken")
		os.WriteFile(broken, []byte("garbage\n"), 0o600)
		src := host()
		src.mountInfoPath = broken
		_, err := check(standRequest(), src)
		wantError(t, err, "line 1: malformed line")
	})
}

func TestCheckRequiresUUID(t *testing.T) {
	_, err := Check(context.Background(), Request{Path: "/mnt/hot/git"})
	wantError(t, err, "UUID of the target disk is required")
}

func TestOSFS(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "file.txt")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatalf("write file: %v", err)
	}
	if err := os.Mkdir(filepath.Join(dir, "sub"), 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	real := osFS{}
	if info, err := real.Lstat(dir); err != nil || !info.IsDir() || info.IsSymlink() {
		t.Errorf("directory = %v, %v", info, err)
	}
	if info, err := real.Lstat(file); err != nil || info.IsDir() || info.IsSymlink() {
		t.Errorf("file = %v, %v", info, err)
	}
	if _, err := real.Lstat(filepath.Join(dir, "missing")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("missing entry error = %v, want not exist", err)
	}
	if names, err := real.Entries(dir); err != nil || strings.Join(names, ",") != "file.txt,sub" {
		t.Errorf("entries = %q, %v", names, err)
	}
	if _, err := real.Entries(file); err == nil {
		t.Errorf("entries of a file: no error")
	}
}

func wantError(t *testing.T, err error, want string) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("error = %v, want it to contain %q", err, want)
	}
}

// standAt is stand() with the disk mounted at /mnt/test and a request for
// /mnt/test/git: the layout the review cases use. The disk holds the PBS
// datastore PBS_ALL, the job git-old and, when entries are given, the target.
func standAt(t *testing.T, entries ...string) (sources, Request) {
	t.Helper()
	src := stand(t)
	src.disks.Disks[0].MountPoint = pointer("/mnt/test")
	src.datastores = []pbsDatastore{{Name: "main", Path: "/mnt/test/PBS_ALL"}}
	src.mounts = mustMounts(t, rootLine, mountLine("36", "25", "8:17", "/", "/mnt/test", "ext4", "/dev/sdb1"))
	tree(&src).dirs = map[string][]string{"/mnt": {"test"}, "/mnt/test": {"PBS_ALL", "git-old"}}
	src.stat = func(name string) (devID, error) {
		if name != "/mnt/test" {
			return devID{}, errors.New("unexpected directory " + name)
		}
		return devID{8, 17}, nil
	}
	if entries != nil {
		tree(&src).dirs["/mnt/test"] = append(tree(&src).dirs["/mnt/test"], "git")
		tree(&src).dirs["/mnt/test/git"] = entries
	}
	req := Request{Path: "/mnt/test/git", UUID: hotUUID, OtherJobs: []string{"/mnt/test/git-old"}}
	return src, req
}

func TestProtectedPathsAreCheckedAsTheyAre(t *testing.T) {
	tests := []struct {
		name       string
		change     func(t *testing.T, src *sources, req *Request)
		wantSafe   bool
		wantReason string
		wantErr    string
	}{
		{name: "datastore at the filesystem root", wantReason: `the target intersects the PBS datastore "root" at /`,
			change: func(_ *testing.T, src *sources, _ *Request) {
				src.datastores = []pbsDatastore{{Name: "root", Path: "/"}}
			}},
		{name: "job at the filesystem root", wantReason: "the target intersects the path / of another job",
			change: func(_ *testing.T, _ *sources, req *Request) { req.OtherJobs = []string{"/"} }},
		{name: "datastore behind a symbolic link", wantReason: "goes through a symbolic link: /mnt/alias",
			change: func(t *testing.T, src *sources, _ *Request) {
				tree(src).link("/mnt/alias")
				src.datastores = []pbsDatastore{{Name: "aliased", Path: "/mnt/alias/git"}}
			}},
		{name: "job behind a symbolic link", wantReason: "the path /mnt/alias of another job goes through a symbolic link: /mnt/alias",
			change: func(t *testing.T, src *sources, req *Request) {
				tree(src).link("/mnt/alias")
				req.OtherJobs = []string{"/mnt/alias"}
			}},
		{name: "datastore behind a symbolic link in the middle of the path", wantReason: "goes through a symbolic link: /mnt/test/alias",
			change: func(t *testing.T, src *sources, _ *Request) {
				tree(src).link("/mnt/test/alias")
				src.datastores = []pbsDatastore{{Name: "aliased", Path: "/mnt/test/alias/data"}}
			}},
		{name: "datastore behind a symbolic link inside the target", wantReason: "goes through a symbolic link: /mnt/test/git/alias",
			change: func(t *testing.T, src *sources, _ *Request) {
				withTarget, _ := standAt(t, "alias")
				src.fs = withTarget.fs
				tree(src).link("/mnt/test/git/alias")
				src.datastores = []pbsDatastore{{Name: "aliased", Path: "/mnt/test/git/alias/data"}}
			}},
		{name: "protected path above a missing directory is still checked", wantReason: `the target intersects the PBS datastore "main" at /mnt/test`,
			change: func(_ *testing.T, src *sources, _ *Request) {
				src.datastores = []pbsDatastore{{Name: "main", Path: "/mnt/test"}}
			}},
		{name: "job with .. before any cleaning", wantReason: `the path "/mnt/../etc/passwd" of another job is not a strict path`,
			change: func(_ *testing.T, _ *sources, req *Request) { req.OtherJobs = []string{"/mnt/../etc/passwd"} }},
		{name: "job path that leaves /mnt", wantReason: `the path "/mnt/test/../../etc" of another job is not a strict path`,
			change: func(_ *testing.T, _ *sources, req *Request) { req.OtherJobs = []string{"/mnt/test/../../etc"} }},
		{name: "relative job path", wantReason: `the path "hot/git" of another job is not a strict path`,
			change: func(_ *testing.T, _ *sources, req *Request) { req.OtherJobs = []string{"hot/git"} }},
		{name: "job path with a trailing slash", wantReason: `the path "/mnt/test/git-old/" of another job is not a strict path`,
			change: func(_ *testing.T, _ *sources, req *Request) { req.OtherJobs = []string{"/mnt/test/git-old/"} }},
		{name: "job path with a control character", wantReason: `the path "/mnt/test/gi\tt" of another job is not a strict path`,
			change: func(_ *testing.T, _ *sources, req *Request) { req.OtherJobs = []string{"/mnt/test/gi\tt"} }},
		{name: "component of a datastore path cannot be inspected", wantErr: "cannot read /mnt/test: permission denied",
			change: func(t *testing.T, src *sources, _ *Request) { src.fs = unreadableFS{tree(src)} }},
		{name: "component of a datastore path is not a directory", wantReason: "goes through a non-directory: /mnt/test/PBS_ALL",
			change: func(t *testing.T, src *sources, _ *Request) { tree(src).file("/mnt/test/PBS_ALL") }},
		{name: "a component of a job path cannot be inspected", wantErr: "cannot inspect /mnt/alias: lstat /mnt/alias: input/output error",
			change: func(t *testing.T, src *sources, req *Request) {
				src.fs = brokenFS{tree(src), map[string]error{"/mnt/alias": errors.New("input/output error")}}
				req.OtherJobs = []string{"/mnt/alias"}
			}},
		{name: "a component of a datastore path cannot be inspected, one by one", wantErr: "cannot inspect /mnt/test/PBS_ALL: lstat /mnt/test/PBS_ALL: input/output error",
			change: func(t *testing.T, src *sources, _ *Request) {
				src.fs = brokenFS{tree(src), map[string]error{"/mnt/test/PBS_ALL": errors.New("input/output error")}}
			}},
		{name: "datastore path in the configuration is not strict", wantErr: `the path "/mnt/test/../x" of the PBS datastore "bad" is not a strict path`,
			change: func(_ *testing.T, src *sources, _ *Request) {
				src.datastores = append(src.datastores, pbsDatastore{Name: "bad", Path: "/mnt/test/../x"})
			}},
		{name: "the target directory cannot be inspected", wantErr: "cannot inspect /mnt/test/git: lstat /mnt/test/git: input/output error",
			change: func(t *testing.T, src *sources, _ *Request) {
				withTarget, _ := standAt(t, "vm")
				src.fs = brokenFS{tree(&withTarget), map[string]error{"/mnt/test/git": errors.New("input/output error")}}
			}},
		{name: "the target directory cannot be read", wantErr: "cannot read /mnt/test/git: permission denied",
			change: func(t *testing.T, src *sources, _ *Request) {
				withTarget, _ := standAt(t, "vm")
				src.fs = unreadableEntriesFS{tree(&withTarget), "/mnt/test/git"}
			}},
		{name: "everything is in order", wantSafe: true},
		{name: "everything is in order with an existing target", wantSafe: true,
			change: func(t *testing.T, src *sources, _ *Request) {
				withTarget, _ := standAt(t, "2026-02-15_0300")
				src.fs = withTarget.fs
			}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			src, req := standAt(t)
			if test.change != nil {
				test.change(t, &src, &req)
			}
			report, err := evaluate(req, src)
			if test.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), test.wantErr) {
					t.Fatalf("error = %v, want it to contain %q", err, test.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("evaluate: %v", err)
			}
			if report.Safe != test.wantSafe {
				t.Fatalf("Safe = %v, want %v; reasons %q", report.Safe, test.wantSafe, report.Reasons)
			}
			if test.wantReason != "" && !strings.Contains(strings.Join(report.Reasons, "\n"), test.wantReason) {
				t.Errorf("reasons %q, want one to contain %q", report.Reasons, test.wantReason)
			}
		})
	}
}

func TestDatastoreSignsAtDiskRoot(t *testing.T) {
	tests := []struct {
		name       string
		entries    []string
		target     []string // entries of the target; nil means the target does not exist
		wantReason string
	}{
		{name: ".chunks at the disk root without a target directory", entries: []string{".chunks"},
			wantReason: "the root of the disk /mnt/test contains .chunks: it is a PBS datastore"},
		{name: "vm at the disk root without a target directory", entries: []string{"vm"},
			wantReason: "the root of the disk /mnt/test contains vm: it may be a PBS datastore, manual check required"},
		{name: "signs at the disk root with an existing target", entries: []string{"ns"}, target: []string{},
			wantReason: "the root of the disk /mnt/test contains ns: it may be a PBS datastore"},
		{name: "lookalike names at the disk root", entries: []string{".chunks.bak", "vm-old", "nsx"}, target: []string{},
			wantReason: ""},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			src, req := standAt(t)
			tree(&src).dirs["/mnt/test"] = append([]string{"PBS_ALL", "git-old"}, test.entries...)
			if test.target != nil {
				tree(&src).dirs["/mnt/test"] = append(tree(&src).dirs["/mnt/test"], "git")
				tree(&src).dirs["/mnt/test/git"] = test.target
			}
			report, err := evaluate(req, src)
			if err != nil {
				t.Fatalf("evaluate: %v", err)
			}
			joined := strings.Join(report.Reasons, "\n")
			if test.wantReason == "" {
				if !report.Safe {
					t.Fatalf("safe = false, reasons %q", report.Reasons)
				}
			} else if report.Safe || !strings.Contains(joined, test.wantReason) {
				t.Errorf("safe = %v, reasons %q, want one to contain %q", report.Safe, report.Reasons, test.wantReason)
			}
		})
	}
}

func TestHiddenMountUnderOvermountedMnt(t *testing.T) {
	// /mnt is overmounted after the disk was mounted: mountinfo still lists
	// the mount of the disk, but the process sees a tmpfs directory there.
	// Nothing in the mount table says so; only the device of the visible
	// directory does.
	mounts := mustMounts(t, rootLine, mountLine("36", "25", "8:17", "/", "/mnt/test", "ext4", "/dev/sdb1"),
		mountLine("40", "25", "0:45", "/", "/mnt", "tmpfs", "tmpfs"))
	tests := []struct {
		name       string
		stat       func(string) (devID, error)
		wantSafe   bool
		wantReason string
	}{
		{name: "visible directory belongs to the tmpfs: the disk is hidden", wantReason: "/mnt/test looks hidden: the visible directory is on device 0:45, the mounted filesystem on 8:17",
			stat: func(string) (devID, error) { return devID{0, 45}, nil }},
		{name: "visible directory belongs to the disk", wantSafe: true,
			stat: func(string) (devID, error) { return devID{8, 17}, nil }},
		{name: "device of the visible directory cannot be read", wantReason: "",
			stat: func(string) (devID, error) { return devID{}, errors.New("permission denied") }},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			src, req := standAt(t)
			src.mounts, src.stat = mounts, test.stat
			report, err := evaluate(req, src)
			if test.wantReason == "" && !test.wantSafe {
				wantError(t, err, "cannot inspect /mnt/test: permission denied")
				return
			}
			if err != nil {
				t.Fatalf("evaluate: %v", err)
			}
			joined := strings.Join(report.Reasons, "\n")
			if report.Safe != test.wantSafe || test.wantReason != "" && !strings.Contains(joined, test.wantReason) {
				t.Errorf("safe = %v, reasons %q; want safe = %v and %q", report.Safe, report.Reasons, test.wantSafe, test.wantReason)
			}
		})
	}
}

func TestNestedMountInsideDiskIsBlocked(t *testing.T) {
	src, req := standAt(t)
	src.mounts = mustMounts(t, rootLine, mountLine("36", "25", "8:17", "/", "/mnt/test", "ext4", "/dev/sdb1"),
		mountLine("40", "25", "0:45", "/", "/mnt/test/data", "tmpfs", "tmpfs"))
	src.stat = func(string) (devID, error) { return devID{8, 17}, nil }
	report, err := evaluate(req, src)
	if err != nil {
		t.Fatalf("evaluate: %v", err)
	}
	want := "/mnt/test/data is mounted inside /mnt/test"
	if report.Safe || !strings.Contains(strings.Join(report.Reasons, "\n"), want) {
		t.Errorf("safe = %v, reasons %q, want %q", report.Safe, report.Reasons, want)
	}
}

func TestPBSConflictClassification(t *testing.T) {
	src := stand(t)
	req := standRequest()
	src.datastores[0].Path = req.Path
	report, err := evaluate(req, src)
	if err != nil || report.Safe || !report.pbsConflict {
		t.Fatal(report, err)
	}
	src.datastores = nil
	req.OtherJobs = []string{req.Path}
	report, err = evaluate(req, src)
	if err != nil || report.Safe || report.pbsConflict {
		t.Fatal(report, err)
	}
}
