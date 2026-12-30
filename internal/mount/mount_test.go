package mount

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/drdevilster-wq/backuppanelGO/internal/disks"
	"github.com/drdevilster-wq/backuppanelGO/internal/target"
)

const hotUUID = "abcd1234-0000-4000-8000-000000000001"

// fakeSystem is the operating-system layer over a synthetic host. Every
// change is recorded, so that a test can prove what happened and what did
// not, and every step can be made to fail.
type fakeSystem struct {
	disks    disks.Result
	state    target.State
	kind     map[string]string   // path -> "", "dir", "link", "mount", "other"
	contents map[string][]string // directory -> names
	devices  map[string]string   // partition or directory -> "major:minor"

	// failures, by step
	failList, failState, failInspect, failDevice, failMkdir error
	failBind, failEntries, failBoundDevice                  error
	failMount, failUnmount                                  error
	inspectBroken                                           string // inspect fails for this path only

	// hooks run at the moment their name says, to change the host in between
	afterSecondList func()
	afterMount      func()
	afterUnmount    func()
	beforeCall      func() // the listing right before the unmount system call (the second one)
	lists           int

	// requireReleased: the unmount system call fails while a descriptor
	// of the mount point is still open, as the kernel would refuse it.
	requireReleased bool
	openBinds       int

	// apply makes a successful change visible in the synthetic host
	apply   bool
	calls   []string
	changes []string
	binds   int
	unsup   bool
}

func newFakeSystem() *fakeSystem {
	return &fakeSystem{
		disks: disks.Result{Disks: []disks.Disk{{
			Device: "/dev/sdb", Partition: "/dev/sdb1", UUID: hotUUID, SizeBytes: 2146435072, InFstab: pointer(false),
		}}},
		state: target.State{
			Mounts: []target.MountPoint{
				{ID: "25", Device: "253:1", Root: "/", Point: "/", Options: "rw,relatime", FSType: "ext4", Source: "/dev/mapper/pbs-root", Super: "rw"},
			},
			Datastores: []target.Datastore{{Name: "main", Path: "/mnt/cold/PBS_ALL"}},
		},
		kind:     map[string]string{"/": "dir", "/mnt": "dir", "/mnt/cold": "mount", "/mnt/cold/PBS_ALL": "dir"},
		contents: map[string][]string{"/mnt": {"cold"}, "/mnt/cold": {"PBS_ALL"}},
		devices:  map[string]string{"/dev/sdb1": "8:17", "/mnt/cold": "8:17"},
		apply:    true,
	}
}

// mounted is the host with the hot disk mounted, as after a successful mount.
func (f *fakeSystem) mounted() *fakeSystem {
	f.disks.Disks[0].MountPoint = pointer("/mnt/hot")
	f.state.Mounts = append(f.state.Mounts, target.MountPoint{
		ID: "36", Device: "8:17", Root: "/", Point: "/mnt/hot", Options: "rw,nosuid,nodev,noexec,relatime",
		FSType: "ext4", Source: "/dev/sdb1", Super: "rw",
	})
	f.kind["/mnt/hot"] = "mount"
	f.contents["/mnt/hot"] = []string{"backup"}
	f.devices["/mnt/hot"] = "8:17"
	return f
}

// withLink puts a symbolic link at link pointing at path: every protected
// path through it is refused.
func (f *fakeSystem) withLink(link, _ string) *fakeSystem {
	f.kind[link] = "link"
	return f
}

func (f *fakeSystem) supported() error {
	if f.unsup {
		return ErrUnsupported
	}
	return nil
}

func (f *fakeSystem) listDisks(context.Context) (disks.Result, error) {
	f.calls = append(f.calls, "listDisks")
	f.lists++
	if f.lists == 2 && f.afterSecondList != nil {
		f.afterSecondList()
	}
	if f.lists == 2 && f.beforeCall != nil {
		f.beforeCall()
	}

	return f.disks, f.failList
}

func (f *fakeSystem) readState(string, string) (target.State, error) {
	f.calls = append(f.calls, "readState")
	return f.state, f.failState
}

func (f *fakeSystem) inspect(path string) (string, error) {
	f.calls = append(f.calls, "inspect "+path)
	if f.failInspect != nil || path == f.inspectBroken {
		return "", errors.New("permission denied")
	}
	return f.kind[path], nil
}

func (f *fakeSystem) device(partition string) (string, error) {
	f.calls = append(f.calls, "device "+partition)
	if f.failDevice != nil {
		return "", f.failDevice
	}
	number, ok := f.devices[partition]
	if !ok {
		return "", errors.New("no device number for " + partition)
	}
	return number, nil
}

func (f *fakeSystem) makeDirectory(mnt, name string) error {
	f.calls = append(f.calls, "mkdir "+name)
	if f.failMkdir != nil {
		return f.failMkdir
	}
	f.changes = append(f.changes, "mkdir "+name)
	if f.apply {
		f.kind[mnt+"/"+name] = "dir"
		f.contents[mnt+"/"+name] = nil
		f.contents[mnt] = append(f.contents[mnt], name)
	}
	return nil
}

func (f *fakeSystem) bind(path string) (bound, error) {
	f.calls = append(f.calls, "bind "+path)
	f.binds++
	if f.failBind != nil {
		return nil, f.failBind
	}
	f.openBinds++
	return &fakeBound{sys: f, dir: path}, nil
}

func (f *fakeSystem) mount(partition string, at bound, options string) error {
	f.calls = append(f.calls, "mount "+at.path())
	if f.failMount != nil {
		return f.failMount
	}
	f.changes = append(f.changes, "mount "+partition+" "+at.path()+" "+options)
	if f.apply {
		mountPoint := at.(*fakeBound).dir
		f.state.Mounts = append(f.state.Mounts, target.MountPoint{
			ID: "99", Device: f.devices[partition], Root: "/", Point: mountPoint,
			Options: "rw," + options + ",relatime", FSType: "ext4", Source: partition, Super: "rw",
		})
		f.kind[mountPoint] = "mount"
		f.devices[mountPoint] = f.devices[partition]
		f.disks.Disks[0].MountPoint = pointer(mountPoint)
	}
	if f.afterMount != nil {
		f.afterMount()
	}
	return nil
}

func (f *fakeSystem) unmount(name string) error {
	f.calls = append(f.calls, "umount "+name)
	if f.requireReleased && f.openBinds != 0 {
		return errors.New("target is busy")
	}
	if f.failUnmount != nil {
		return f.failUnmount
	}
	f.changes = append(f.changes, "umount "+name)
	if f.apply {
		mountPoint := name
		for i, m := range f.state.Mounts {
			if m.Point == mountPoint {
				f.state.Mounts = append(f.state.Mounts[:i], f.state.Mounts[i+1:]...)
				break
			}
		}
		f.kind[mountPoint] = "dir"
		f.disks.Disks[0].MountPoint = nil
	}
	if f.afterUnmount != nil {
		f.afterUnmount()
	}
	return nil
}

// fakeBound is a directory held by a descriptor in the synthetic host.
type fakeBound struct {
	sys    *fakeSystem
	dir    string
	closed bool
}

func (b *fakeBound) entries() ([]string, error) {
	b.sys.calls = append(b.sys.calls, "entries "+b.dir)
	if b.sys.failEntries != nil {
		return nil, b.sys.failEntries
	}
	return b.sys.contents[b.dir], nil
}

func (b *fakeBound) device() (string, error) {
	b.sys.calls = append(b.sys.calls, "boundDevice "+b.dir)
	if b.sys.failBoundDevice != nil {
		return "", b.sys.failBoundDevice
	}
	number, ok := b.sys.devices[b.dir]
	if !ok {
		return "", errors.New("no device number for " + b.dir)
	}
	return number, nil
}

func (b *fakeBound) path() string { return "/proc/self/fd/" + strings.TrimPrefix(b.dir, "/") }

func (b *fakeBound) name() string { return b.dir }

func (b *fakeBound) close() error {
	if b.closed {
		return nil
	}
	b.closed = true
	b.sys.openBinds--
	return nil
}

func pointer[T any](value T) *T { return &value }

func testOptions() Options {
	return Options{Mnt: "/mnt", MountInfo: "mountinfo", PBSConfig: "datastore.cfg"}
}

const mountHot = "mount /dev/sdb1 /proc/self/fd/mnt/hot " + MountFlags

func TestMount(t *testing.T) {
	tests := []struct {
		name        string
		prepare     func(f *fakeSystem, req *MountRequest)
		wantOK      bool
		wantCreated bool
		wantReason  string
		wantErr     string
		wantChanges []string
		dryRun      bool
	}{
		{name: "success: the mount point is created", wantOK: true, wantCreated: true,
			wantChanges: []string{"mkdir hot", mountHot}},
		{name: "success: an existing empty directory is reused", wantOK: true,
			prepare:     func(f *fakeSystem, _ *MountRequest) { f.kind["/mnt/hot"] = "dir"; f.contents["/mnt/hot"] = nil },
			wantChanges: []string{mountHot}},
		{name: "fstab unknown", wantReason: "fstab", prepare: func(f *fakeSystem, _ *MountRequest) { f.disks.Disks[0].InFstab = nil }},
		{name: "reserved point", wantReason: "fstab", prepare: func(f *fakeSystem, _ *MountRequest) { f.disks.Reserved = []string{"/mnt/hot"} }},
		{name: "fstab managed", wantReason: "fstab",
			prepare: func(f *fakeSystem, _ *MountRequest) { f.disks.Disks[0].InFstab = pointer(true) },
		},
		{name: "UUID in another letter case", wantOK: true, wantCreated: true,
			prepare:     func(_ *fakeSystem, req *MountRequest) { req.UUID = strings.ToUpper(hotUUID) },
			wantChanges: []string{"mkdir hot", mountHot}},
		{name: "an active path on another disk does not block", wantOK: true, wantCreated: true,
			prepare: func(f *fakeSystem, req *MountRequest) {
				f.kind["/mnt/cold/git"] = "dir"
				req.ActivePaths = []string{"/mnt/cold/git"}
			},
			wantChanges: []string{"mkdir hot", mountHot}},
		{name: "dry run with an existing directory: nothing is touched", wantReason: "dry run",
			prepare: func(f *fakeSystem, _ *MountRequest) { f.kind["/mnt/hot"] = "dir"; f.contents["/mnt/hot"] = nil },
			dryRun:  true},
		{name: "dry run with a missing directory: nothing is created", wantReason: "dry run: the mount point does not exist",
			wantChanges: nil, dryRun: true},

		{name: "no UUID", wantReason: "the expected UUID of the disk is required",
			prepare: func(_ *fakeSystem, req *MountRequest) { req.UUID = "" }},
		{name: "invalid name with a slash", wantReason: "is not a valid mount point name",
			prepare: func(_ *fakeSystem, req *MountRequest) { req.Name = "hot/sub" }},
		{name: "active path is not strict", wantReason: `the active path "/mnt/hot/../x" is not a strict path`,
			prepare: func(_ *fakeSystem, req *MountRequest) { req.ActivePaths = []string{"/mnt/hot/../x"} }},
		{name: "unknown UUID", wantReason: "no available disk has UUID",
			prepare: func(_ *fakeSystem, req *MountRequest) { req.UUID = "00000000-0000-0000-0000-000000000000" }},
		{name: "UUID in conflict", wantReason: "is carried by",
			prepare: func(f *fakeSystem, _ *MountRequest) {
				f.disks = disks.Result{Conflicts: []disks.Conflict{{UUID: hotUUID, Partitions: []string{"/dev/sdb1", "/dev/sdc1"}}}}
			}},
		{name: "several disks carry the UUID in the list", wantReason: "several available disks have UUID",
			prepare: func(f *fakeSystem, _ *MountRequest) {
				f.disks.Disks = append(f.disks.Disks, disks.Disk{Device: "/dev/sdc", Partition: "/dev/sdc1", UUID: hotUUID})
			}},
		{name: "already mounted", wantReason: "already mounted at /mnt/hot",
			prepare: func(f *fakeSystem, _ *MountRequest) { f.mounted() }},
		{name: "mount point is a mount point already", wantReason: "is already a mount point of",
			prepare: func(f *fakeSystem, req *MountRequest) {
				req.Name = "cold"
				f.state.Mounts = append(f.state.Mounts, target.MountPoint{ID: "36", Device: "8:17", Root: "/", Point: "/mnt/cold", FSType: "ext4", Source: "/dev/sdc1", Super: "rw"})
			}},
		{name: "mount point lies inside a mount", wantReason: "lies inside the mounted",
			prepare: func(f *fakeSystem, _ *MountRequest) {
				f.state.Mounts = append(f.state.Mounts, target.MountPoint{ID: "40", Device: "0:45", Root: "/", Point: "/mnt", FSType: "tmpfs", Source: "tmpfs"})
			}},
		{name: "mount point intersects a PBS datastore", wantReason: "intersects the PBS datastore",
			prepare: func(_ *fakeSystem, req *MountRequest) { req.Name = "cold" }},
		{name: "mount point intersects an active path", wantReason: "intersects the active path /mnt/hot/git",
			prepare: func(_ *fakeSystem, req *MountRequest) { req.ActivePaths = []string{"/mnt/hot/git"} }},
		{name: "mount point is an active path itself", wantReason: "intersects the active path /mnt/hot",
			prepare: func(_ *fakeSystem, req *MountRequest) { req.ActivePaths = []string{"/mnt/hot"} }},
		{name: "a PBS datastore path goes through a symbolic link", wantReason: "/mnt/cold-link/PBS_ALL goes through a symbolic link: /mnt/cold-link",
			prepare: func(f *fakeSystem, _ *MountRequest) {
				f.withLink("/mnt/cold-link", "/mnt/cold")
				f.state.Datastores = []target.Datastore{{Name: "main", Path: "/mnt/cold-link/PBS_ALL"}}
			}},
		{name: "an active path goes through a symbolic link", wantReason: "/mnt/alias/git goes through a symbolic link: /mnt/alias",
			prepare: func(f *fakeSystem, req *MountRequest) {
				f.withLink("/mnt/alias", "/mnt/cold")
				req.ActivePaths = []string{"/mnt/alias/git"}
			}},
		{name: "an active path goes through a non-directory", wantReason: "goes through something that is not a directory: /mnt/cold/PBS_ALL",
			prepare: func(f *fakeSystem, req *MountRequest) {
				f.kind["/mnt/cold/PBS_ALL"] = "other"
				req.ActivePaths = []string{"/mnt/cold/PBS_ALL/git"}
			}},
		{name: "a component of an active path cannot be inspected", wantErr: "cannot inspect /mnt/alias",
			prepare: func(f *fakeSystem, req *MountRequest) {
				f.kind["/mnt/alias"] = "dir"
				f.inspectBroken = "/mnt/alias"
				req.ActivePaths = []string{"/mnt/alias/git"}
			}},
		{name: "/mnt is a symbolic link: the protected paths through it are refused first", wantReason: "goes through a symbolic link: /mnt",
			prepare: func(f *fakeSystem, _ *MountRequest) { f.kind["/mnt"] = "link" }},
		{name: "mount point is a symbolic link", wantReason: "/mnt/hot is a symbolic link or not a directory",
			prepare: func(f *fakeSystem, _ *MountRequest) { f.kind["/mnt/hot"] = "link" }},
		{name: "mount point is a regular file", wantReason: "/mnt/hot is a symbolic link or not a directory",
			prepare: func(f *fakeSystem, _ *MountRequest) { f.kind["/mnt/hot"] = "other" }},
		{name: "mount point is not empty after the second plan", wantReason: "/mnt/hot is not empty: late-file",
			prepare: func(f *fakeSystem, _ *MountRequest) {
				f.kind["/mnt/hot"] = "dir"
				f.afterSecondList = func() { f.contents["/mnt/hot"] = []string{"late-file"} }
			}},
		{name: "the disk got mounted elsewhere meanwhile: the created directory is kept", wantReason: "already mounted at /mnt/other",
			prepare: func(f *fakeSystem, _ *MountRequest) {
				f.afterSecondList = func() { f.disks.Disks[0].MountPoint = pointer("/mnt/other") }
			},
			wantChanges: []string{"mkdir hot"}},
		{name: "device node cannot be read: the created directory is kept", wantErr: "no device number",
			prepare:     func(f *fakeSystem, _ *MountRequest) { f.failDevice = errors.New("no device number") },
			wantChanges: []string{"mkdir hot"}},
		{name: "mount fails: the created directory is kept", wantReason: "mount failed",
			prepare:     func(f *fakeSystem, _ *MountRequest) { f.failMount = errors.New("wrong fs type") },
			wantChanges: []string{"mkdir hot"}},
		{name: "mount fails on a reused directory: the directory is kept", wantReason: "mount failed",
			prepare: func(f *fakeSystem, _ *MountRequest) {
				f.kind["/mnt/hot"] = "dir"
				f.failMount = errors.New("wrong fs type")
			}},
		{name: "the mount point cannot be bound", wantErr: "cannot bind /mnt/hot",
			prepare:     func(f *fakeSystem, _ *MountRequest) { f.failBind = errors.New("too many levels of symbolic links") },
			wantChanges: []string{"mkdir hot"}},
		{name: "the bound directory cannot be read", wantErr: "cannot read /mnt/hot",
			prepare: func(f *fakeSystem, _ *MountRequest) {
				f.failEntries = errors.New("permission denied")
			},
			wantChanges: []string{"mkdir hot"}},
		{name: "verification fails: mounted without nosuid in the per-mount options", wantReason: "mounted without nosuid",
			prepare: func(f *fakeSystem, _ *MountRequest) {
				f.afterMount = func() { f.state.Mounts[len(f.state.Mounts)-1].Options = "rw,nodev,noexec,relatime" }
			},
			wantChanges: []string{"mkdir hot", mountHot}},
		{name: "verification passes with the real per-mount options and superblock rw", wantOK: true, wantCreated: true,
			prepare: func(f *fakeSystem, _ *MountRequest) {
				f.afterMount = func() {
					last := &f.state.Mounts[len(f.state.Mounts)-1]
					last.Options, last.Super = "rw,nosuid,nodev,noexec,relatime", "rw"
				}
			},
			wantChanges: []string{"mkdir hot", mountHot}},
		{name: "verification fails: the superblock options do not count", wantReason: "mounted without nosuid",
			prepare: func(f *fakeSystem, _ *MountRequest) {
				f.afterMount = func() {
					last := &f.state.Mounts[len(f.state.Mounts)-1]
					last.Options, last.Super = "rw,relatime", "rw,nosuid,nodev,noexec"
				}
			},
			wantChanges: []string{"mkdir hot", mountHot}},
		{name: "verification fails: the mount did not appear", wantReason: "0 filesystems are mounted",
			prepare:     func(f *fakeSystem, _ *MountRequest) { f.apply = false },
			wantChanges: []string{"mkdir hot", mountHot}},
		{name: "verification fails: the disks show the disk elsewhere", wantReason: "is mounted at /mnt/other after the mount",
			prepare: func(f *fakeSystem, _ *MountRequest) {
				f.afterMount = func() { f.disks.Disks[0].MountPoint = pointer("/mnt/other") }
			},
			wantChanges: []string{"mkdir hot", mountHot}},
		{name: "verification fails: the disk is not listed after the mount", wantReason: "is not listed after the mount",
			prepare: func(f *fakeSystem, _ *MountRequest) {
				f.afterMount = func() { f.disks = disks.Result{Disks: []disks.Disk{}} }
			},
			wantChanges: []string{"mkdir hot", mountHot}},
		{name: "disks cannot be listed", wantErr: "lsblk failed",
			prepare: func(f *fakeSystem, _ *MountRequest) { f.failList = errors.New("lsblk failed") }},
		{name: "PBS configuration is unreadable", wantErr: "PBS configuration",
			prepare: func(f *fakeSystem, _ *MountRequest) { f.failState = errors.New("PBS configuration is absent") }},
		{name: "mount point cannot be inspected", wantErr: "cannot inspect /mnt/hot",
			prepare: func(f *fakeSystem, _ *MountRequest) { f.inspectBroken = "/mnt/hot" }},
		{name: "directory cannot be created", wantReason: "cannot create /mnt/hot",
			prepare: func(f *fakeSystem, _ *MountRequest) { f.failMkdir = errors.New("permission denied") }},
		{name: "the disks cannot be re-listed before the change: the created directory is kept", wantErr: "lsblk failed",
			prepare: func(f *fakeSystem, _ *MountRequest) {
				f.afterSecondList = func() { f.failList = errors.New("lsblk failed") }
			},
			wantChanges: []string{"mkdir hot"}},
		{name: "the state cannot be re-read before the change: the created directory is kept", wantErr: "input/output error",
			prepare: func(f *fakeSystem, _ *MountRequest) {
				f.afterSecondList = func() { f.failState = errors.New("input/output error") }
			},
			wantChanges: []string{"mkdir hot"}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			f := newFakeSystem()
			req := MountRequest{UUID: hotUUID, Name: "hot"}
			opt := testOptions()
			opt.DryRun = test.dryRun
			if test.prepare != nil {
				test.prepare(f, &req)
			}
			result, err := mountWith(context.Background(), req, opt, f)
			check(t, result, err, test.wantOK, test.wantReason, test.wantErr, f.changes, test.wantChanges)
			if result.Created != test.wantCreated {
				t.Errorf("Created = %v, want %v", result.Created, test.wantCreated)
			}
			if test.wantOK && (result.Mount != "/mnt/hot" || result.Device != "/dev/sdb1" || result.Action != "mount") {
				t.Errorf("result = %+v; mount /mnt/hot of /dev/sdb1 expected", result)
			}
			if f.binds == 0 && test.wantOK {
				t.Errorf("the mount point was not bound to a descriptor")
			}
		})
	}
}

func TestUnmount(t *testing.T) {
	tests := []struct {
		name        string
		prepare     func(f *fakeSystem, req *UnmountRequest)
		wantOK      bool
		wantReason  string
		wantErr     string
		wantChanges []string
		dryRun      bool
	}{
		{name: "success: the directory is kept", wantOK: true,
			prepare:     func(f *fakeSystem, _ *UnmountRequest) { f.mounted() },
			wantChanges: []string{"umount /mnt/hot"}},
		{name: "fstab managed", wantReason: "fstab",
			prepare: func(f *fakeSystem, _ *UnmountRequest) {
				f.mounted()
				f.disks.Disks[0].InFstab = pointer(true)
			},
		},
		{name: "an active path on another disk does not block", wantOK: true,
			prepare: func(f *fakeSystem, req *UnmountRequest) {
				f.mounted()
				f.kind["/mnt/cold/git"] = "dir"
				req.ActivePaths = []string{"/mnt/cold/git"}
			},
			wantChanges: []string{"umount /mnt/hot"}},
		{name: "an active path at the disk root blocks", wantReason: "the active path /mnt/hot intersects /mnt/hot",
			prepare: func(f *fakeSystem, req *UnmountRequest) {
				f.mounted()
				req.ActivePaths = []string{"/mnt/hot"}
			}},
		{name: "an active path in a subdirectory blocks", wantReason: "the active path /mnt/hot/month/git intersects /mnt/hot",
			prepare: func(f *fakeSystem, req *UnmountRequest) {
				f.mounted()
				req.ActivePaths = []string{"/mnt/hot/month/git"}
			}},
		{name: "an active path above the disk blocks", wantReason: "the active path /mnt intersects /mnt/hot",
			prepare: func(f *fakeSystem, req *UnmountRequest) {
				f.mounted()
				req.ActivePaths = []string{"/mnt"}
			}},
		{name: "dry run: nothing is touched", wantReason: "dry run",
			prepare: func(f *fakeSystem, _ *UnmountRequest) { f.mounted() }, dryRun: true},

		{name: "no UUID", wantReason: "the expected UUID of the disk is required",
			prepare: func(_ *fakeSystem, req *UnmountRequest) { req.UUID = "" }},
		{name: "active path is not strict", wantReason: `the active path "/mnt/hot/../x" is not a strict path`,
			prepare: func(f *fakeSystem, req *UnmountRequest) {
				f.mounted()
				req.ActivePaths = []string{"/mnt/hot/../x"}
			}},
		{name: "unknown UUID", wantReason: "no available disk has UUID",
			prepare: func(_ *fakeSystem, req *UnmountRequest) { req.UUID = "00000000-0000-0000-0000-000000000000" }},
		{name: "UUID in conflict", wantReason: "is carried by",
			prepare: func(f *fakeSystem, _ *UnmountRequest) {
				f.mounted()
				f.disks = disks.Result{Conflicts: []disks.Conflict{{UUID: hotUUID, Partitions: []string{"/dev/sdb1", "/dev/sdc1"}}}}
			}},
		{name: "several disks carry the UUID in the list", wantReason: "several available disks have UUID",
			prepare: func(f *fakeSystem, _ *UnmountRequest) {
				f.mounted()
				f.disks.Disks = append(f.disks.Disks, disks.Disk{Device: "/dev/sdc", Partition: "/dev/sdc1", UUID: hotUUID})
			}},
		{name: "not mounted", wantReason: "is not mounted"},
		{name: "several filesystems at the mount point", wantReason: "several filesystems are mounted at /mnt/hot",
			prepare: func(f *fakeSystem, _ *UnmountRequest) {
				f.mounted()
				f.state.Mounts = append(f.state.Mounts, target.MountPoint{ID: "37", Device: "8:33", Root: "/", Point: "/mnt/hot", FSType: "ext4", Source: "/dev/sdc1", Super: "rw"})
			}},
		{name: "bind mount of the same device", wantReason: "also mounted at /mnt/hot-copy: a bind mount",
			prepare: func(f *fakeSystem, _ *UnmountRequest) {
				f.mounted()
				f.state.Mounts = append(f.state.Mounts, target.MountPoint{ID: "37", Device: "8:17", Root: "/", Point: "/mnt/hot-copy", FSType: "ext4", Source: "/dev/sdb1", Super: "rw"})
			}},
		{name: "a filesystem is mounted inside", wantReason: "/mnt/hot/data is mounted inside /mnt/hot",
			prepare: func(f *fakeSystem, _ *UnmountRequest) {
				f.mounted()
				f.state.Mounts = append(f.state.Mounts, target.MountPoint{ID: "37", Device: "0:45", Root: "/", Point: "/mnt/hot/data", FSType: "tmpfs", Source: "tmpfs"})
			}},
		{name: "the mount is a bind of a subdirectory", wantReason: "not an ext4 filesystem mounted at its root",
			prepare: func(f *fakeSystem, _ *UnmountRequest) {
				f.mounted()
				f.state.Mounts[1].Root = "/backup"
			}},
		{name: "the PBS datastore lies on the disk", wantReason: `the PBS datastore "main" at /mnt/hot/PBS_ALL intersects /mnt/hot`,
			prepare: func(f *fakeSystem, _ *UnmountRequest) {
				f.mounted()
				f.state.Datastores = []target.Datastore{{Name: "main", Path: "/mnt/hot/PBS_ALL"}}
			}},
		{name: "the PBS datastore lies in a subdirectory of the disk", wantReason: `the PBS datastore "main" at /mnt/hot/a/b/pbs intersects /mnt/hot`,
			prepare: func(f *fakeSystem, _ *UnmountRequest) {
				f.mounted()
				f.state.Datastores = []target.Datastore{{Name: "main", Path: "/mnt/hot/a/b/pbs"}}
			}},
		{name: "an active path goes through a symbolic link", wantReason: "/mnt/alias/git goes through a symbolic link: /mnt/alias",
			prepare: func(f *fakeSystem, req *UnmountRequest) {
				f.mounted()
				f.withLink("/mnt/alias", "/mnt/hot")
				req.ActivePaths = []string{"/mnt/alias/git"}
			}},
		{name: "the mount point contains .chunks", wantReason: "contains .chunks, vm: it is a PBS datastore",
			prepare: func(f *fakeSystem, _ *UnmountRequest) {
				f.mounted()
				f.contents["/mnt/hot"] = []string{".chunks", "vm"}
			}},
		{name: "the mount point contains vm", wantReason: "contains vm: it may be a PBS datastore",
			prepare: func(f *fakeSystem, _ *UnmountRequest) {
				f.mounted()
				f.contents["/mnt/hot"] = []string{"vm"}
			}},
		{name: "the visible directory is on another device", wantReason: "/mnt/hot shows device 0:45, the mount table says 8:17",
			prepare: func(f *fakeSystem, _ *UnmountRequest) {
				f.mounted()
				f.devices["/mnt/hot"] = "0:45"
			}},
		{name: "the visible device cannot be read", wantErr: "cannot identify /mnt/hot",
			prepare: func(f *fakeSystem, _ *UnmountRequest) {
				f.mounted()
				f.failBoundDevice = errors.New("input/output error")
			}},
		{name: "the device of the partition is not the expected one", wantReason: "/dev/sdb1 is device 8:33",
			prepare: func(f *fakeSystem, _ *UnmountRequest) {
				f.mounted()
				f.devices["/dev/sdb1"] = "8:33"
			}},
		{name: "device node cannot be read", wantErr: "no device number",
			prepare: func(f *fakeSystem, _ *UnmountRequest) {
				f.mounted()
				f.failDevice = errors.New("no device number")
			}},
		{name: "unmount fails", wantReason: "unmount failed",
			prepare: func(f *fakeSystem, _ *UnmountRequest) {
				f.mounted()
				f.failUnmount = errors.New("target is busy")
			}},
		{name: "verification fails: still mounted", wantReason: "is still a mount point of",
			prepare: func(f *fakeSystem, _ *UnmountRequest) {
				f.mounted()
				f.apply = false
			},
			wantChanges: []string{"umount /mnt/hot"}},
		{name: "verification fails: the disks still show the disk mounted", wantReason: "is still listed as mounted",
			prepare: func(f *fakeSystem, _ *UnmountRequest) {
				f.mounted()
				f.afterUnmount = func() { f.disks.Disks[0].MountPoint = pointer("/mnt/hot") }
			},
			wantChanges: []string{"umount /mnt/hot"}},
		{name: "the directory did not survive the unmount", wantReason: "is not a plain directory any more",
			prepare: func(f *fakeSystem, _ *UnmountRequest) {
				f.mounted()
				f.afterUnmount = func() { f.kind["/mnt/hot"] = "" }
			},
			wantChanges: []string{"umount /mnt/hot"}},
		{name: "the mount point cannot be bound", wantErr: "cannot bind /mnt/hot",
			prepare: func(f *fakeSystem, _ *UnmountRequest) {
				f.mounted()
				f.failBind = errors.New("too many levels of symbolic links")
			}},
		{name: "the mount point cannot be read", wantErr: "cannot read /mnt/hot",
			prepare: func(f *fakeSystem, _ *UnmountRequest) {
				f.mounted()
				f.failEntries = errors.New("permission denied")
			}},
		{name: "the descriptor is released before the system call", wantOK: true,
			prepare: func(f *fakeSystem, _ *UnmountRequest) {
				f.mounted()
				f.requireReleased = true
			},
			wantChanges: []string{"umount /mnt/hot"}},
		{name: "the disks changed right before the system call: no unmount", wantReason: "the state changed before the unmount: /mnt/other is listed as mounted, but the mount table does not show it",
			prepare: func(f *fakeSystem, _ *UnmountRequest) {
				f.mounted()
				f.beforeCall = func() { f.disks.Disks[0].MountPoint = pointer("/mnt/other") }
			}},
		{name: "the mount table changed right before the system call: no unmount", wantReason: "the state changed before the unmount: /mnt/hot is listed as mounted, but the mount table does not show it",
			prepare: func(f *fakeSystem, _ *UnmountRequest) {
				f.mounted()
				f.beforeCall = func() { f.state.Mounts = f.state.Mounts[:1] }
			}},
		{name: "a PBS datastore appeared right before the system call: no unmount", wantReason: "the state changed before the unmount: the PBS datastore",
			prepare: func(f *fakeSystem, _ *UnmountRequest) {
				f.mounted()
				f.beforeCall = func() {
					f.state.Datastores = []target.Datastore{{Name: "late", Path: "/mnt/hot/PBS_ALL"}}
				}
			}},
		{name: "the visible device changed right before the system call: no unmount", wantReason: "the state changed before the unmount: /mnt/hot shows device 0:45",
			prepare: func(f *fakeSystem, _ *UnmountRequest) {
				f.mounted()
				f.beforeCall = func() { f.devices["/mnt/hot"] = "0:45" }
			}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			f := newFakeSystem()
			req := UnmountRequest{UUID: hotUUID}
			opt := testOptions()
			opt.DryRun = test.dryRun
			if test.prepare != nil {
				test.prepare(f, &req)
			}
			result, err := unmountWith(context.Background(), req, opt, f)
			check(t, result, err, test.wantOK, test.wantReason, test.wantErr, f.changes, test.wantChanges)
			if test.wantOK && (result.Mount != "/mnt/hot" || result.Action != "unmount") {
				t.Errorf("result = %+v; mount /mnt/hot expected", result)
			}
			if f.binds == 0 && test.wantOK {
				t.Errorf("the mount point was not bound to a descriptor")
			}
		})
	}
}

func check(t *testing.T, result Result, err error, wantOK bool, wantReason, wantErr string, got, want []string) {
	t.Helper()
	if wantErr != "" {
		if err == nil || !strings.Contains(err.Error(), wantErr) {
			t.Fatalf("error = %v, want it to contain %q", err, wantErr)
		}
		if strings.Join(got, "|") != strings.Join(want, "|") {
			t.Errorf("the failed operation changed the host: %q, want %q", got, want)
		}
		return
	}
	if err != nil {
		t.Fatalf("operation: %v", err)
	}
	if result.OK != wantOK {
		t.Fatalf("OK = %v, want %v; reasons %q", result.OK, wantOK, result.Reasons)
	}
	if wantReason != "" && !strings.Contains(strings.Join(result.Reasons, "\n"), wantReason) {
		t.Errorf("reasons %q, want one to contain %q", result.Reasons, wantReason)
	}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("changes %q, want %q", got, want)
	}
}

// Nothing is ever removed: a directory that Mount made stays through every
// later refusal, and no system call of removal exists in the layer.
func TestNothingIsEverRemoved(t *testing.T) {
	f := newFakeSystem()
	f.failMount = errors.New("wrong fs type")
	if _, err := mountWith(context.Background(), MountRequest{UUID: hotUUID, Name: "hot"}, testOptions(), f); err != nil {
		t.Fatalf("mountWith: %v", err)
	}
	if len(f.changes) != 1 || f.changes[0] != "mkdir hot" {
		t.Errorf("changes = %q; want only the directory to be made", f.changes)
	}
	if f.kind["/mnt/hot"] != "dir" {
		t.Errorf("the directory was removed after the failure")
	}
}

func TestRefusesWithoutLinux(t *testing.T) {
	f := newFakeSystem()
	f.unsup = true
	if _, err := mountWith(context.Background(), MountRequest{UUID: hotUUID, Name: "hot"}, testOptions(), f); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("mount on an unsupported system error = %v, want ErrUnsupported", err)
	}
	if _, err := unmountWith(context.Background(), UnmountRequest{UUID: hotUUID}, testOptions(), f); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("unmount on an unsupported system error = %v, want ErrUnsupported", err)
	}
	if len(f.changes) != 0 || len(f.calls) != 0 {
		t.Errorf("the unsupported system was used: calls %q, changes %q", f.calls, f.changes)
	}
}

func TestNilAndCancelledContext(t *testing.T) {
	if _, err := mountWith(nil, MountRequest{UUID: hotUUID, Name: "hot"}, testOptions(), newFakeSystem()); err == nil {
		t.Fatalf("mount with a nil context returned no error")
	}
	if _, err := unmountWith(nil, UnmountRequest{UUID: hotUUID}, testOptions(), newFakeSystem()); err == nil {
		t.Fatalf("unmount with a nil context returned no error")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	f := newFakeSystem()
	if _, err := mountWith(ctx, MountRequest{UUID: hotUUID, Name: "hot"}, testOptions(), f); !errors.Is(err, context.Canceled) {
		t.Fatalf("mount with a cancelled context error = %v, want context.Canceled", err)
	}
	if len(f.calls) != 0 {
		t.Errorf("the cancelled mount touched the host: %q", f.calls)
	}
}

func TestIsMountName(t *testing.T) {
	for name, want := range map[string]bool{
		"hot": true, "HDD3-HOT": true, "cold_2026": true, "usb.hdd": true, "hot-1": true,
		"": false, ".hot": false, "hot/sub": false, "..": false, ".": false, "hot name": false, "hot\t": false,
		"-": false, strings.Repeat("a", 81): false,
	} {
		if got := isMountName(name); got != want {
			t.Errorf("isMountName(%q) = %v, want %v", name, got, want)
		}
	}
}

func TestDefaultOptions(t *testing.T) {
	opt := DefaultOptions()
	if opt.Mnt != "/mnt" || opt.MountInfo != target.MountInfoPath || opt.PBSConfig != target.PBSConfigPath || opt.DryRun {
		t.Errorf("DefaultOptions = %+v", opt)
	}
}
