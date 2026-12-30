package target

import (
	"context"
	"errors"
	"io/fs"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

// overlapCounter measures how many reads of the host run at the same time;
// the serialization test shares one between several layers.
type overlapCounter struct{ inside, max int32 }

func (c *overlapCounter) enter() {
	if n := atomic.AddInt32(&c.inside, 1); n > atomic.LoadInt32(&c.max) {
		atomic.StoreInt32(&c.max, n)
	}
}

func (c *overlapCounter) leave() { atomic.AddInt32(&c.inside, -1) }

// fakePreparer is the operating-system layer of Prepare over the synthetic
// tree of fakeFS. Every directory that is bound gets an inode, so that a
// replacement is seen the way the real layer sees it. Every change is
// recorded, and every step can be made to fail, or the host changed at a
// chosen moment.
type fakePreparer struct {
	src     sources      // what read returns
	fs      *fakeFS      // the tree the layer works on
	probeOS *fakeProbeOS // the layer of the write test, with its failures
	unsup   bool         // the system is not Linux

	reads      int
	beforeRead map[int]func() // runs at the start of the n-th read, before its state is taken
	readErr    error
	readDelay  time.Duration // makes every read slow, for the serialization test
	overlap    *overlapCounter

	openErr      error            // openParent fails
	identityErr  error            // identity of a bound directory fails
	devices      map[string]devID // bound directory -> device; 8:17 when not listed
	mkdirErr     error            // makeSubdirectory fails with it
	beforeMkdir  func()           // runs inside makeSubdirectory, before anything is made
	afterMkdir   func()           // runs after the directory was made
	openChildErr error            // openSubdirectory of the target fails
	afterOpen    func()           // runs after the target was bound
	entriesErr   error            // entries of the target fail
	stillErrAt   map[int]error    // the n-th stillName fails

	inodes map[string]uint64 // name -> inode of the directory that is bound there
	next   uint64
	opened int
	closed int

	changes  []string // what was done to the host
	attempts []string // every step, changes included
}

// prepareStand is the layout of the review cases, see standAt: the disk at
// /mnt/test holds the datastore PBS_ALL and the job git-old, and the new
// job wants /mnt/test/git, which does not exist; target puts it there. The
// request starts in the given mode.
func prepareStand(t *testing.T, mode Mode) (*fakePreparer, PrepareRequest) {
	t.Helper()
	src, req := standAt(t)
	f := &fakePreparer{
		src: src, fs: tree(&src), probeOS: newFakeProbeOS(), inodes: map[string]uint64{},
		beforeRead: map[int]func(){}, stillErrAt: map[int]error{},
	}
	for name := range f.fs.dirs {
		f.inodeOf(name)
	}
	return f, PrepareRequest{Mode: mode, Request: req}
}

// tree is the synthetic tree the layer works on; a test may wrap it as the
// file system of the sources, the tree itself stays this one.
func (f *fakePreparer) tree() *fakeFS { return f.fs }

// target puts the target directory into the tree with the given entries;
// none means empty.
func (f *fakePreparer) target(names ...string) {
	f.tree().dirs["/mnt/test"] = append(f.tree().dirs["/mnt/test"], "git")
	f.tree().dirs["/mnt/test/git"] = names
	f.inodeOf("/mnt/test/git")
}

// inodeOf is the inode of the directory at name; a name that was never
// looked at gets one.
func (f *fakePreparer) inodeOf(name string) uint64 {
	if _, ok := f.inodes[name]; !ok {
		f.next++
		f.inodes[name] = f.next
	}
	return f.inodes[name]
}

// replace stands for a directory that was renamed away while another one
// was made at its name: the name leads to another inode.
func (f *fakePreparer) replace(name string) {
	f.next++
	f.inodes[name] = f.next
}

func (f *fakePreparer) supported() error {
	if f.unsup {
		return ErrUnsupported
	}
	return nil
}

func (f *fakePreparer) read(ctx context.Context) (sources, error) {
	f.attempts = append(f.attempts, "read")
	if err := ctx.Err(); err != nil {
		return sources{}, err
	}
	if f.overlap != nil {
		f.overlap.enter()
	}
	time.Sleep(f.readDelay)
	if f.overlap != nil {
		f.overlap.leave()
	}
	f.reads++
	if hook := f.beforeRead[f.reads]; hook != nil {
		hook()
	}
	if f.readErr != nil {
		return sources{}, f.readErr
	}
	return f.src, nil
}

func (f *fakePreparer) openParent(mountPoint string) (prepareDirectory, error) {
	f.attempts = append(f.attempts, "openParent "+mountPoint)
	if f.openErr != nil {
		return nil, f.openErr
	}
	if err := f.chainError(mountPoint); err != nil {
		return nil, err
	}
	if _, ok := f.tree().dirs[mountPoint]; !ok {
		return nil, &fs.PathError{Op: "open", Path: mountPoint, Err: fs.ErrNotExist}
	}
	f.opened++
	return &fakeDirectory{sys: f, name: mountPoint, inode: f.inodeOf(mountPoint)}, nil
}

func (f *fakePreparer) probe() probeOS { return f.probeOS }

// chainError refuses a name that goes through a symbolic link, as the real
// layer does: it opens every component without following a link.
func (f *fakePreparer) chainError(name string) error {
	prefix := ""
	for _, component := range strings.Split(name, "/") {
		if component == "" {
			prefix = "/"
			continue
		}
		prefix = strings.TrimSuffix(prefix, "/") + "/" + component
		if f.tree().links[prefix] {
			return &fs.PathError{Op: "open", Path: prefix, Err: syscall.ELOOP}
		}
	}
	return nil
}

// fakeDirectory is a directory bound in the synthetic host by its name and
// its inode.
type fakeDirectory struct {
	sys    *fakePreparer
	name   string
	inode  uint64
	closed bool
}

func (d *fakeDirectory) identity() (devID, uint64, error) {
	if d.sys.identityErr != nil {
		return devID{}, 0, d.sys.identityErr
	}
	if device, ok := d.sys.devices[d.name]; ok {
		return device, d.inode, nil
	}
	return devID{8, 17}, d.inode, nil
}

func (d *fakeDirectory) freeBytes() (uint64, error) {
	return (&fakeProbeDirectory{os: d.sys.probeOS}).freeBytes()
}

func (d *fakeDirectory) createTemporary() (probeFile, error) {
	return (&fakeProbeDirectory{os: d.sys.probeOS}).createTemporary()
}

// stillName: the name leads to the bound directory when no symbolic link
// sits on the way and the name carries the very inode that was bound. A
// replacement can be decided for a chosen call, as in the fake of the write
// test, and so can a failure of the re-check.
func (d *fakeDirectory) stillName(name string) (bool, error) {
	d.sys.attempts = append(d.sys.attempts, "stillName "+name)
	d.sys.probeOS.nameCalls++
	if err := d.sys.chainError(name); err != nil {
		return false, err
	}
	if err := d.sys.stillErrAt[d.sys.probeOS.nameCalls]; err != nil {
		return false, err
	}
	if d.sys.probeOS.replacedAt == d.sys.probeOS.nameCalls {
		return false, nil
	}
	return d.sys.inodeOf(name) == d.inode, nil
}

func (d *fakeDirectory) entries() ([]string, error) {
	d.sys.attempts = append(d.sys.attempts, "entries "+d.name)
	if d.sys.entriesErr != nil {
		return nil, d.sys.entriesErr
	}
	names, ok := d.sys.tree().dirs[d.name]
	if !ok {
		return nil, &fs.PathError{Op: "open", Path: d.name, Err: fs.ErrNotExist}
	}
	return slices.Clone(names), nil
}

func (d *fakeDirectory) makeSubdirectory(name string) error {
	d.sys.attempts = append(d.sys.attempts, "mkdirat "+name)
	if d.sys.beforeMkdir != nil {
		d.sys.beforeMkdir()
	}
	if d.sys.mkdirErr != nil {
		return d.sys.mkdirErr
	}
	tree := d.sys.tree()
	child := d.name + "/" + name
	_, taken := tree.dirs[child]
	if taken || tree.files[child] || tree.links[child] {
		return &fs.PathError{Op: "mkdir", Path: child, Err: fs.ErrExist}
	}
	tree.dirs[d.name] = append(tree.dirs[d.name], name)
	tree.dirs[child] = nil
	d.sys.changes = append(d.sys.changes, "mkdirat "+name)
	if d.sys.afterMkdir != nil {
		d.sys.afterMkdir()
	}
	return nil
}

func (d *fakeDirectory) openSubdirectory(name string) (prepareDirectory, error) {
	child := d.name + "/" + name
	d.sys.attempts = append(d.sys.attempts, "openat "+child)
	if d.sys.openChildErr != nil {
		return nil, d.sys.openChildErr
	}
	tree := d.sys.tree()
	switch {
	case tree.links[child]:
		return nil, &fs.PathError{Op: "open", Path: child, Err: syscall.ELOOP}
	case tree.files[child]:
		return nil, &fs.PathError{Op: "open", Path: child, Err: syscall.ENOTDIR}
	}
	if _, ok := tree.dirs[child]; !ok {
		return nil, &fs.PathError{Op: "open", Path: child, Err: fs.ErrNotExist}
	}
	d.sys.opened++
	bound := &fakeDirectory{sys: d.sys, name: child, inode: d.sys.inodeOf(child)}
	if d.sys.afterOpen != nil {
		d.sys.afterOpen()
	}
	return bound, nil
}

func (d *fakeDirectory) close() error {
	if d.closed {
		return nil
	}
	d.closed = true
	d.sys.closed++
	return nil
}

var (
	_ preparer         = (*fakePreparer)(nil)
	_ prepareDirectory = (*fakeDirectory)(nil)
)

// flakyFS serves the tree but refuses lstat of one name from its n-th call
// on: the state changes between two looks at the same name.
type flakyFS struct {
	*fakeFS
	name   string
	failAt int
	calls  int
}

func (f *flakyFS) Lstat(name string) (entry, error) {
	if name == f.name {
		f.calls++
		if f.calls >= f.failAt {
			return nil, &fs.PathError{Op: "lstat", Path: name, Err: errors.New("input/output error")}
		}
	}
	return f.fakeFS.Lstat(name)
}

// flakyDevice answers the device of the partition until its n-th call, and
// fails from then on.
func flakyDevice(failAt int) func(string) (string, error) {
	calls := 0
	return func(string) (string, error) {
		calls++
		if calls >= failAt {
			return "", errors.New("no device number for /dev/sdb1")
		}
		return "8:17", nil
	}
}

// prepareCase is one review case of Prepare. By default the target is
// missing, the mode is create-new, nothing is made, nothing is written and
// the result is refused without an error.
type prepareCase struct {
	name        string
	prepare     func(f *fakePreparer, req *PrepareRequest, cancel context.CancelFunc)
	wantStatus  Status
	wantCreated bool
	wantReason  string // contained in the reasons
	wantCount   int    // exact number of reasons when set
	wantErr     string // contained in the error
	wantLeft    bool   // the error is a LeftBehindError
	wantMade    int    // directories made
	wantProbe   bool   // the write test ran and passed
	wantRefused bool   // the write test ran and refused
	wantReads   int    // reads of the host when set
	wantEmpty   *bool  // Empty of the result when set
	wantEntries []string
	// wantEntryCount is the number of entries the result must count when
	// set; wantEntries are then the first ones it must list.
	wantEntryCount int
	checkFstab     bool  // InFstab of the result is compared with wantFstab
	wantFstab      *bool // nil means InFstab must be nil
}

// status is the expected status: a case that names none is refused, and a
// case whose error leaves a directory behind ends failed.
func (test prepareCase) status() Status {
	switch {
	case test.wantStatus != "":
		return test.wantStatus
	case test.wantLeft:
		return StatusFailed
	}
	return StatusRefused
}

// withTarget is the preparation of a case whose target exists, with the
// given entries, in the given mode.
func withTarget(mode Mode, confirm bool, entries ...string) func(f *fakePreparer, req *PrepareRequest, _ context.CancelFunc) {
	return func(f *fakePreparer, req *PrepareRequest, _ context.CancelFunc) {
		f.target(entries...)
		req.Mode, req.ConfirmMirrorRisk = mode, confirm
	}
}

func TestPrepare(t *testing.T) {
	tests := []prepareCase{
		// The three modes
		{name: "create-new makes the directory", wantStatus: StatusCreated, wantCreated: true, wantMade: 1, wantProbe: true,
			wantEmpty: pointer(true), wantReads: 3, prepare: func(*fakePreparer, *PrepareRequest, context.CancelFunc) {}},
		{name: "scheduled-new makes the directory", wantStatus: StatusCreated, wantCreated: true, wantMade: 1, wantProbe: true,
			wantEmpty: pointer(true), wantReads: 3,
			prepare: func(_ *fakePreparer, req *PrepareRequest, _ context.CancelFunc) { req.Mode = ModeScheduledNew }},
		{name: "create-new makes the directory whatever the confirmation says", wantStatus: StatusCreated, wantCreated: true, wantMade: 1, wantProbe: true,
			prepare: func(_ *fakePreparer, req *PrepareRequest, _ context.CancelFunc) { req.ConfirmMirrorRisk = true }},
		{name: "select-existing takes an empty directory and makes nothing", wantStatus: StatusSelected, wantProbe: true,
			wantEmpty: pointer(true), wantReads: 2, prepare: withTarget(ModeSelectExisting, false)},
		{name: "select-existing takes a non-empty directory once the risk is confirmed", wantStatus: StatusSelected, wantProbe: true,
			wantEmpty: pointer(false), wantEntries: []string{".hidden", "2026-02-15_0300"}, wantReads: 2,
			prepare: withTarget(ModeSelectExisting, true, "2026-02-15_0300", ".hidden")},
		{name: "select-existing asks for the confirmation of a non-empty directory and writes nothing",
			wantStatus: StatusConfirmation, wantCount: 1, wantEmpty: pointer(false), wantReads: 1,
			wantEntries: []string{".hidden", "2026-02-15_0300"},
			wantReason:  "/mnt/test/git is not empty: .hidden, 2026-02-15_0300. Mirroring deletes from the target every file the source does not have; the risk must be confirmed explicitly",
			prepare:     withTarget(ModeSelectExisting, false, "2026-02-15_0300", ".hidden")},
		{name: "a hidden file alone makes the directory non-empty", wantStatus: StatusConfirmation, wantEntries: []string{".git"}, wantReads: 1,
			prepare: withTarget(ModeSelectExisting, false, ".git")},
		{name: "a directory with many entries: the first ten are named and all of them are counted", wantStatus: StatusConfirmation, wantReads: 1,
			wantEntryCount: 13, wantEmpty: pointer(false),
			wantEntries: []string{".a", "b01", "b02", "b03", "b04", "b05", "b06", "b07", "b08", "b09"},
			wantReason:  "13 entries, the first ones being .a, b01",
			prepare:     withTarget(ModeSelectExisting, false, "b12", ".a", "b01", "b02", "b03", "b04", "b05", "b06", "b07", "b08", "b09", "b10", "b11")},
		{name: "select-existing refuses a missing directory and makes nothing", wantReads: 1,
			wantReason: "/mnt/test/git does not exist: the mode select-existing takes a directory that is there and makes nothing when it is missing",
			prepare:    func(_ *fakePreparer, req *PrepareRequest, _ context.CancelFunc) { req.Mode = ModeSelectExisting }},
		{name: "select-existing makes a missing directory not, whatever is confirmed", wantReads: 1, wantReason: "does not exist",
			prepare: func(_ *fakePreparer, req *PrepareRequest, _ context.CancelFunc) {
				req.Mode, req.ConfirmMirrorRisk = ModeSelectExisting, true
			}},
		{name: "create-new refuses an existing empty directory and never adopts it", wantReads: 1,
			wantReason: "/mnt/test/git already exists: the mode create-new makes a new directory and never adopts one that is there",
			prepare:    withTarget(ModeCreateNew, false)},
		{name: "create-new refuses an existing non-empty directory whatever is confirmed", wantReads: 1, wantReason: "never adopts one that is there",
			prepare: withTarget(ModeCreateNew, true, "README.md")},
		{name: "scheduled-new refuses an existing empty directory whatever is confirmed", wantReads: 1,
			wantReason: "/mnt/test/git already exists: a job by schedule gets a new empty directory, and an existing one, empty or not, is refused whatever is confirmed",
			prepare:    withTarget(ModeScheduledNew, true)},
		{name: "scheduled-new refuses an existing non-empty directory", wantReads: 1, wantReason: "already exists: a job by schedule",
			prepare: withTarget(ModeScheduledNew, false, "README.md")},
		{name: "an unknown mode is refused before the host is read", wantReason: `"force" is not a known mode: create-new, select-existing or scheduled-new`,
			prepare: func(_ *fakePreparer, req *PrepareRequest, _ context.CancelFunc) { req.Mode = "force" }},
		{name: "no mode is refused before the host is read", wantReason: `"" is not a known mode`,
			prepare: func(_ *fakePreparer, req *PrepareRequest, _ context.CancelFunc) { req.Mode = "" }},
		{name: "a mode in another letter case is not a mode", wantReason: `"Create-New" is not a known mode`,
			prepare: func(_ *fakePreparer, req *PrepareRequest, _ context.CancelFunc) { req.Mode = "Create-New" }},

		// The rules that need no host
		{name: "path is not strict", wantReason: "is not a strict /mnt/<disk>/<target> path",
			prepare: func(_ *fakePreparer, req *PrepareRequest, _ context.CancelFunc) { req.Path = "/mnt/test/git/" }},
		{name: "UUID is missing", wantReason: "the UUID of the target disk is required",
			prepare: func(_ *fakePreparer, req *PrepareRequest, _ context.CancelFunc) { req.UUID = "" }},
		{name: "a lookalike of a sign is a fine name", wantStatus: StatusCreated, wantCreated: true, wantMade: 1, wantProbe: true,
			prepare: func(_ *fakePreparer, req *PrepareRequest, _ context.CancelFunc) { req.Path = "/mnt/test/vm-old" }},
		{name: "a sign in another letter case is no sign on ext4", wantStatus: StatusCreated, wantCreated: true, wantMade: 1, wantProbe: true,
			prepare: func(_ *fakePreparer, req *PrepareRequest, _ context.CancelFunc) { req.Path = "/mnt/test/VM" }},

		// Check refuses before anything is changed
		{name: "Check refuses: the target intersects a PBS datastore", wantReads: 1, wantReason: `the target intersects the PBS datastore "hot" at /mnt/test/git`,
			prepare: func(f *fakePreparer, _ *PrepareRequest, _ context.CancelFunc) {
				f.src.datastores = []pbsDatastore{{Name: "hot", Path: "/mnt/test/git"}}
			}},
		{name: "Check refuses: another job has the path", wantReads: 1, wantReason: "the target intersects the path /mnt/test/git of another job",
			prepare: func(_ *fakePreparer, req *PrepareRequest, _ context.CancelFunc) {
				req.OtherJobs = []string{"/mnt/test/git"}
			}},
		{name: "Check refuses: the disk is not mounted", wantReads: 1, wantReason: "is not mounted at /mnt/test",
			prepare: func(f *fakePreparer, _ *PrepareRequest, _ context.CancelFunc) { f.src.disks.Disks[0].MountPoint = nil }},
		{name: "Check refuses: a filesystem is mounted inside the disk", wantReads: 1, wantReason: "is mounted inside /mnt/test",
			prepare: func(f *fakePreparer, _ *PrepareRequest, _ context.CancelFunc) {
				f.src.mounts = mustMounts(t, rootLine, mountLine("36", "25", "8:17", "/", "/mnt/test", "ext4", "/dev/sdb1"),
					mountLine("40", "25", "0:45", "/", "/mnt/test/data", "tmpfs", "tmpfs"))
			}},
		{name: "Check refuses: /mnt is a symbolic link", wantReads: 1, wantReason: "/mnt is a symbolic link",
			prepare: func(f *fakePreparer, _ *PrepareRequest, _ context.CancelFunc) { f.tree().link("/mnt") }},
		{name: "Check refuses: a sign of a datastore at the root of the disk", wantReads: 1, wantReason: "the root of the disk /mnt/test contains vm",
			prepare: func(f *fakePreparer, _ *PrepareRequest, _ context.CancelFunc) {
				f.tree().dirs["/mnt/test"] = append(f.tree().dirs["/mnt/test"], "vm")
			}},
		{name: "Check refuses with every reason at once", wantCount: 2, wantReason: "of another job", wantReads: 1,
			prepare: func(f *fakePreparer, req *PrepareRequest, _ context.CancelFunc) {
				req.OtherJobs = []string{"/mnt/test/git"}
				f.src.datastores = []pbsDatastore{{Name: "hot", Path: "/mnt/test/git/pbs"}}
			}},
		{name: "the target became a symbolic link after the first look", wantReads: 1, wantReason: "/mnt/test/git is a symbolic link",
			prepare: func(f *fakePreparer, _ *PrepareRequest, _ context.CancelFunc) {
				f.beforeRead[1] = func() { f.tree().link("/mnt/test/git") }
			}},
		{name: "the PBS configuration is absent", wantReads: 1, wantErr: "PBS configuration is absent",
			prepare: func(f *fakePreparer, _ *PrepareRequest, _ context.CancelFunc) {
				f.readErr = errors.New("target: PBS configuration is absent: /etc/proxmox-backup/datastore.cfg")
			}},
		{name: "the disks cannot be listed", wantReads: 1, wantErr: "cannot read the host: lsblk failed",
			prepare: func(f *fakePreparer, _ *PrepareRequest, _ context.CancelFunc) { f.readErr = errors.New("lsblk failed") }},
		{name: "a component of the host cannot be inspected", wantReads: 1, wantErr: "cannot inspect /mnt",
			prepare: func(f *fakePreparer, _ *PrepareRequest, _ context.CancelFunc) {
				f.src.fs = failingFS{err: errors.New("permission denied")}
			}},
		{name: "the target cannot be looked at between Check and the mode rule", wantReads: 1, wantErr: "cannot inspect /mnt/test/git",
			prepare: func(f *fakePreparer, _ *PrepareRequest, _ context.CancelFunc) {
				f.src.fs = &flakyFS{fakeFS: f.tree(), name: "/mnt/test/git", failAt: 2}
			}},
		{name: "the device of the partition cannot be read after Check", wantReads: 1, wantErr: "target: no device number",
			prepare: func(f *fakePreparer, _ *PrepareRequest, _ context.CancelFunc) { f.src.deviceID = flakyDevice(2) }},

		// The root of the disk is bound to a descriptor
		{name: "the root of the disk cannot be opened", wantReads: 1, wantErr: "cannot open /mnt/test",
			prepare: func(f *fakePreparer, _ *PrepareRequest, _ context.CancelFunc) {
				f.openErr = errors.New("input/output error")
			}},
		{name: "the bound root of the disk cannot be identified", wantReads: 1, wantErr: "cannot identify /mnt/test",
			prepare: func(f *fakePreparer, _ *PrepareRequest, _ context.CancelFunc) {
				f.identityErr = errors.New("input/output error")
			}},
		{name: "the root of the disk is on another device", wantReads: 1, wantReason: "/mnt/test is on device 0:45, the disk with UUID " + hotUUID + " is device 8:17",
			prepare: func(f *fakePreparer, _ *PrepareRequest, _ context.CancelFunc) {
				f.devices = map[string]devID{"/mnt/test": {0, 45}}
			}},
		{name: "the root of the disk was replaced before the directory is made", wantReads: 2,
			wantReason: "/mnt/test is no longer the directory that was checked: it was replaced before /mnt/test/git could be made",
			prepare: func(f *fakePreparer, _ *PrepareRequest, _ context.CancelFunc) {
				f.beforeRead[2] = func() { f.replace("/mnt/test") }
			}},
		{name: "the root of the disk was replaced right before mkdirat", wantReads: 2, wantReason: "it was replaced before /mnt/test/git could be made",
			prepare: func(f *fakePreparer, _ *PrepareRequest, _ context.CancelFunc) { f.probeOS.replacedAt = 1 }},

		// Right before the directory is made
		{name: "the target appeared before the directory is made, and the second check sees it", wantReads: 2,
			wantReason: "the host changed before the directory could be made: /mnt/test/git already exists: the mode create-new makes a new directory and never adopts one that is there",
			prepare: func(f *fakePreparer, _ *PrepareRequest, _ context.CancelFunc) {
				f.beforeRead[2] = func() { f.target() }
			}},
		{name: "the target appeared right before mkdirat: EEXIST, and it is never adopted", wantReads: 2,
			wantReason: "/mnt/test/git appeared before it could be made: a directory that is already there is never adopted in the mode create-new",
			prepare:    func(f *fakePreparer, _ *PrepareRequest, _ context.CancelFunc) { f.beforeMkdir = func() { f.target() } }},
		{name: "mkdirat answers EEXIST", wantReads: 2, wantReason: "appeared before it could be made",
			prepare: func(f *fakePreparer, _ *PrepareRequest, _ context.CancelFunc) { f.mkdirErr = fs.ErrExist }},
		{name: "a PBS datastore appeared before the directory is made", wantReads: 2,
			wantReason: `the host changed before the directory could be made: the target intersects the PBS datastore "late" at /mnt/test/git/pbs`,
			prepare: func(f *fakePreparer, _ *PrepareRequest, _ context.CancelFunc) {
				f.beforeRead[2] = func() { f.src.datastores = []pbsDatastore{{Name: "late", Path: "/mnt/test/git/pbs"}} }
			}},
		{name: "the disk vanished before the directory is made", wantReads: 2,
			wantReason: "the host changed before the directory could be made: disk /dev/sdb1 with UUID",
			prepare: func(f *fakePreparer, _ *PrepareRequest, _ context.CancelFunc) {
				f.beforeRead[2] = func() { f.src.disks.Disks[0].MountPoint = nil }
			}},
		{name: "the root of the disk is on another device before the directory is made", wantReads: 2,
			wantReason: "the host changed before the directory could be made: /mnt/test is on device 0:45",
			prepare: func(f *fakePreparer, _ *PrepareRequest, _ context.CancelFunc) {
				f.beforeRead[2] = func() { f.devices = map[string]devID{"/mnt/test": {0, 45}} }
			}},
		{name: "the host cannot be read before the directory is made", wantReads: 2, wantErr: "right before the directory is made: lsblk failed",
			prepare: func(f *fakePreparer, _ *PrepareRequest, _ context.CancelFunc) {
				f.beforeRead[2] = func() { f.readErr = errors.New("lsblk failed") }
			}},
		{name: "the host cannot be checked before the directory is made", wantReads: 2, wantErr: "cannot inspect /mnt",
			prepare: func(f *fakePreparer, _ *PrepareRequest, _ context.CancelFunc) {
				f.beforeRead[2] = func() { f.src.fs = failingFS{err: errors.New("permission denied")} }
			}},
		{name: "the device of the partition cannot be read before the directory is made", wantReads: 2, wantErr: "target: no device number",
			prepare: func(f *fakePreparer, _ *PrepareRequest, _ context.CancelFunc) { f.src.deviceID = flakyDevice(4) }},
		{name: "the target cannot be looked at before the directory is made", wantReads: 2, wantErr: "cannot inspect /mnt/test/git",
			prepare: func(f *fakePreparer, _ *PrepareRequest, _ context.CancelFunc) {
				f.src.fs = &flakyFS{fakeFS: f.tree(), name: "/mnt/test/git", failAt: 4}
			}},
		{name: "the bound root of the disk cannot be identified before the directory is made", wantReads: 2, wantErr: "cannot identify /mnt/test",
			prepare: func(f *fakePreparer, _ *PrepareRequest, _ context.CancelFunc) {
				f.beforeRead[2] = func() { f.identityErr = errors.New("input/output error") }
			}},
		{name: "the root of the disk cannot be re-checked before the directory is made", wantReads: 2, wantErr: "cannot re-check /mnt/test before the directory is made",
			prepare: func(f *fakePreparer, _ *PrepareRequest, _ context.CancelFunc) {
				f.stillErrAt[1] = errors.New("permission denied")
			}},
		{name: "cancelled before the directory is made", wantReads: 2, wantErr: "context canceled",
			prepare: func(f *fakePreparer, _ *PrepareRequest, cancel context.CancelFunc) { f.beforeRead[2] = cancel }},
		{name: "mkdirat fails", wantReads: 2, wantReason: "cannot make /mnt/test/git: permission denied",
			prepare: func(f *fakePreparer, _ *PrepareRequest, _ context.CancelFunc) {
				f.mkdirErr = errors.New("permission denied")
			}},

		// After the directory was made it is left in place, whatever happens
		{name: "the root of the disk was replaced while the directory was made", wantStatus: StatusFailed, wantCreated: true, wantCount: 2, wantReads: 2,
			wantReason: "/mnt/test is no longer the directory that was checked: it was replaced while /mnt/test/git was made",
			prepare: func(f *fakePreparer, _ *PrepareRequest, _ context.CancelFunc) {
				f.afterMkdir = func() { f.replace("/mnt/test") }
			}},
		{name: "the root of the disk became a symbolic link while the directory was made", wantReads: 2, wantErr: "cannot re-check /mnt/test after the directory was made", wantLeft: true,
			prepare: func(f *fakePreparer, _ *PrepareRequest, _ context.CancelFunc) {
				f.afterMkdir = func() { f.tree().link("/mnt/test") }
			}},
		{name: "the directory that was made is no longer at its name", wantStatus: StatusFailed, wantCreated: true, wantCount: 2, wantReads: 2,
			wantReason: "/mnt/test/git is no longer the directory that was made: it was replaced",
			prepare: func(f *fakePreparer, _ *PrepareRequest, _ context.CancelFunc) {
				f.afterOpen = func() { f.replace("/mnt/test/git") }
			}},
		{name: "the directory cannot be opened after it was made", wantReads: 2, wantErr: "cannot open the directory that was made: permission denied", wantLeft: true,
			prepare: func(f *fakePreparer, _ *PrepareRequest, _ context.CancelFunc) {
				f.afterMkdir = func() { f.openChildErr = errors.New("permission denied") }
			}},
		{name: "the directory is not empty after it was made", wantStatus: StatusFailed, wantCreated: true, wantCount: 2, wantReads: 2,
			wantReason: "/mnt/test/git is not empty after it was made: late",
			prepare: func(f *fakePreparer, _ *PrepareRequest, _ context.CancelFunc) {
				f.afterMkdir = func() { f.tree().dirs["/mnt/test/git"] = []string{"late"} }
			}},
		{name: "the directory cannot be read", wantReads: 2, wantErr: "cannot read /mnt/test/git after it was made: permission denied", wantLeft: true,
			prepare: func(f *fakePreparer, _ *PrepareRequest, _ context.CancelFunc) {
				f.entriesErr = errors.New("permission denied")
			}},
		{name: "cancelled after the directory was made", wantReads: 2, wantErr: "context canceled", wantLeft: true,
			prepare: func(f *fakePreparer, _ *PrepareRequest, cancel context.CancelFunc) { f.afterMkdir = cancel }},
		{name: "a PBS datastore appeared after the directory was made", wantStatus: StatusFailed, wantCreated: true, wantCount: 3, wantReads: 3,
			wantReason: `the target intersects the PBS datastore "late" at /mnt/test/git/pbs`,
			prepare: func(f *fakePreparer, _ *PrepareRequest, _ context.CancelFunc) {
				f.beforeRead[3] = func() { f.src.datastores = []pbsDatastore{{Name: "late", Path: "/mnt/test/git/pbs"}} }
			}},
		{name: "the disk vanished after the directory was made", wantStatus: StatusFailed, wantCreated: true, wantCount: 3, wantReads: 3,
			wantReason: "disk /dev/sdb1 with UUID",
			prepare: func(f *fakePreparer, _ *PrepareRequest, _ context.CancelFunc) {
				f.beforeRead[3] = func() { f.src.disks.Disks[0].MountPoint = nil }
			}},
		{name: "the host cannot be read after the directory was made", wantReads: 3, wantErr: "the host cannot be read after the directory was made: lsblk failed", wantLeft: true,
			prepare: func(f *fakePreparer, _ *PrepareRequest, _ context.CancelFunc) {
				f.afterMkdir = func() { f.readErr = errors.New("lsblk failed") }
			}},
		{name: "the host cannot be checked after the directory was made", wantReads: 3, wantErr: "the host cannot be checked after the directory was made: target: cannot inspect", wantLeft: true,
			prepare: func(f *fakePreparer, _ *PrepareRequest, _ context.CancelFunc) {
				f.beforeRead[3] = func() { f.src.fs = failingFS{err: errors.New("permission denied")} }
			}},
		{name: "the write test refuses after the directory was made", wantStatus: StatusFailed, wantCreated: true, wantCount: 2, wantReads: 3, wantRefused: true,
			wantReason: "only 4096 bytes are available on /mnt/test/git",
			prepare:    func(f *fakePreparer, _ *PrepareRequest, _ context.CancelFunc) { f.probeOS.free = 4096 }},
		{name: "the write test fails after the directory was made", wantStatus: StatusFailed, wantCreated: true, wantCount: 2, wantReads: 3, wantRefused: true,
			wantReason: "cannot create the temporary file: operation not supported",
			prepare: func(f *fakePreparer, _ *PrepareRequest, _ context.CancelFunc) {
				f.probeOS.createErr = errors.New("operation not supported")
			}},
		{name: "the directory is replaced before the write", wantStatus: StatusFailed, wantCreated: true, wantCount: 2, wantReads: 3, wantRefused: true,
			wantReason: "it was replaced before the write test",
			prepare:    func(f *fakePreparer, _ *PrepareRequest, _ context.CancelFunc) { f.probeOS.replacedAt = 4 }},
		{name: "the directory is replaced during the write test", wantStatus: StatusFailed, wantCreated: true, wantCount: 2, wantReads: 3, wantRefused: true,
			wantReason: "it was replaced during the write test",
			prepare:    func(f *fakePreparer, _ *PrepareRequest, _ context.CancelFunc) { f.probeOS.replacedAt = 5 }},
		{name: "the name cannot be re-checked before the write", wantReads: 3, wantErr: "cannot re-check /mnt/test/git before the write", wantLeft: true,
			prepare: func(f *fakePreparer, _ *PrepareRequest, _ context.CancelFunc) {
				f.stillErrAt[4] = errors.New("permission denied")
			}},
		{name: "the name cannot be re-checked after the write", wantReads: 3, wantErr: "cannot re-check /mnt/test/git after the write", wantLeft: true,
			prepare: func(f *fakePreparer, _ *PrepareRequest, _ context.CancelFunc) {
				f.stillErrAt[5] = errors.New("permission denied")
			}},
		{name: "cancelled after the last check", wantReads: 3, wantErr: "context canceled", wantLeft: true,
			prepare: func(f *fakePreparer, _ *PrepareRequest, cancel context.CancelFunc) { f.beforeRead[3] = cancel }},

		// An existing directory that was taken: nothing was made
		{name: "select-existing: the directory is gone before it is opened", wantReads: 1,
			wantReason: "/mnt/test/git is gone: it was there at the check, and the mode select-existing makes nothing",
			prepare: func(f *fakePreparer, req *PrepareRequest, cancel context.CancelFunc) {
				withTarget(ModeSelectExisting, false)(f, req, cancel)
				f.openChildErr = &fs.PathError{Op: "open", Path: "/mnt/test/git", Err: fs.ErrNotExist}
			}},
		{name: "select-existing: the directory became a symbolic link before it is opened", wantReads: 1,
			wantReason: "/mnt/test/git is a symbolic link or not a directory any more",
			prepare: func(f *fakePreparer, req *PrepareRequest, cancel context.CancelFunc) {
				withTarget(ModeSelectExisting, false)(f, req, cancel)
				f.openChildErr = &fs.PathError{Op: "open", Path: "/mnt/test/git", Err: syscall.ELOOP}
			}},
		{name: "select-existing: the directory became a file before it is opened", wantReads: 1,
			wantReason: "/mnt/test/git is a symbolic link or not a directory any more",
			prepare: func(f *fakePreparer, req *PrepareRequest, cancel context.CancelFunc) {
				withTarget(ModeSelectExisting, false)(f, req, cancel)
				f.openChildErr = &fs.PathError{Op: "open", Path: "/mnt/test/git", Err: syscall.ENOTDIR}
			}},
		{name: "select-existing: the directory cannot be opened", wantReads: 1, wantErr: "cannot open /mnt/test/git: permission denied",
			prepare: func(f *fakePreparer, req *PrepareRequest, cancel context.CancelFunc) {
				withTarget(ModeSelectExisting, false)(f, req, cancel)
				f.openChildErr = errors.New("permission denied")
			}},
		{name: "select-existing: the directory was replaced after it was taken", wantStatus: StatusFailed, wantCount: 1, wantReads: 1,
			wantReason: "/mnt/test/git is no longer the directory that was taken: it was replaced",
			prepare: func(f *fakePreparer, req *PrepareRequest, cancel context.CancelFunc) {
				withTarget(ModeSelectExisting, false)(f, req, cancel)
				f.afterOpen = func() { f.replace("/mnt/test/git") }
			}},
		{name: "select-existing: the bound directory cannot be re-checked", wantStatus: StatusFailed, wantReads: 1,
			wantErr: "cannot re-check /mnt/test/git after it was taken",
			prepare: func(f *fakePreparer, req *PrepareRequest, cancel context.CancelFunc) {
				withTarget(ModeSelectExisting, false)(f, req, cancel)
				f.stillErrAt[1] = errors.New("permission denied")
			}},
		{name: "select-existing: the directory cannot be read", wantStatus: StatusFailed, wantReads: 1, wantErr: "cannot read /mnt/test/git after it was taken: permission denied",
			prepare: func(f *fakePreparer, req *PrepareRequest, cancel context.CancelFunc) {
				withTarget(ModeSelectExisting, false)(f, req, cancel)
				f.entriesErr = errors.New("permission denied")
			}},
		{name: "select-existing: a PBS datastore appeared after the directory was taken", wantStatus: StatusFailed, wantCount: 2, wantReads: 2,
			wantReason: `the target intersects the PBS datastore "late" at /mnt/test/git`,
			prepare: func(f *fakePreparer, req *PrepareRequest, cancel context.CancelFunc) {
				withTarget(ModeSelectExisting, true, "README.md")(f, req, cancel)
				f.beforeRead[2] = func() { f.src.datastores = []pbsDatastore{{Name: "late", Path: "/mnt/test/git"}} }
			}},
		{name: "select-existing: the write test refuses", wantStatus: StatusFailed, wantCount: 1, wantReads: 2, wantRefused: true,
			wantReason: "only 4096 bytes are available on /mnt/test/git",
			prepare: func(f *fakePreparer, req *PrepareRequest, cancel context.CancelFunc) {
				withTarget(ModeSelectExisting, true, "README.md")(f, req, cancel)
				f.probeOS.free = 4096
			}},
		{name: "select-existing: the directory is replaced before the write", wantStatus: StatusFailed, wantCount: 1, wantReads: 2, wantRefused: true,
			wantReason: "it was replaced before the write test",
			prepare: func(f *fakePreparer, req *PrepareRequest, cancel context.CancelFunc) {
				withTarget(ModeSelectExisting, false)(f, req, cancel)
				f.probeOS.replacedAt = 2
			}},
		{name: "select-existing: the name cannot be re-checked after the write", wantStatus: StatusFailed, wantReads: 2, wantErr: "cannot re-check /mnt/test/git after the write",
			prepare: func(f *fakePreparer, req *PrepareRequest, cancel context.CancelFunc) {
				withTarget(ModeSelectExisting, false)(f, req, cancel)
				f.stillErrAt[3] = errors.New("permission denied")
			}},
		{name: "select-existing: the host cannot be read after the directory was taken", wantStatus: StatusFailed, wantReads: 2,
			wantErr: "target: the host cannot be read after the directory was taken: lsblk failed",
			prepare: func(f *fakePreparer, req *PrepareRequest, cancel context.CancelFunc) {
				withTarget(ModeSelectExisting, false)(f, req, cancel)
				f.afterOpen = func() { f.readErr = errors.New("lsblk failed") }
			}},

		// fstab is informational only
		{name: "an fstab entry does not influence the outcome and is reported", wantStatus: StatusCreated, wantCreated: true, wantMade: 1, wantProbe: true,
			checkFstab: true, wantFstab: pointer(true),
			prepare: func(f *fakePreparer, _ *PrepareRequest, _ context.CancelFunc) {
				f.src.disks.Disks[0].InFstab = pointer(true)
			}},
		{name: "an unreadable fstab does not influence the outcome", wantStatus: StatusCreated, wantCreated: true, wantMade: 1, wantProbe: true,
			checkFstab: true, wantFstab: nil,
			prepare: func(f *fakePreparer, _ *PrepareRequest, _ context.CancelFunc) { f.src.disks.Disks[0].InFstab = nil }},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			f, req := prepareStand(t, ModeCreateNew)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if test.prepare == nil {
				t.Fatalf("the case has no preparation")
			}
			test.prepare(f, &req, cancel)
			result, err := prepareWith(ctx, req, f)
			checkPrepared(t, f, req, result, err, test)
		})
	}
}

// The names of the four signs of a datastore are refused as target names in
// every mode, before the host is read: made in the root of the disk, each
// would exclude the whole disk from the targets.
func TestPrepareRefusesSignNames(t *testing.T) {
	for _, mode := range []Mode{ModeCreateNew, ModeSelectExisting, ModeScheduledNew} {
		for _, sign := range []string{".chunks", "ns", "vm", "ct"} {
			t.Run(string(mode)+" "+sign, func(t *testing.T) {
				f, req := prepareStand(t, mode)
				req.Path = "/mnt/test/" + sign
				result, err := prepareWith(context.Background(), req, f)
				if err != nil {
					t.Fatalf("Prepare: %v", err)
				}
				want := "/mnt/test/" + sign + " may not be a target: " + sign + " in the root of the disk is a sign of a PBS datastore"
				if result.Status != StatusRefused || len(result.Reasons) != 1 || !strings.Contains(result.Reasons[0], want) {
					t.Errorf("result = %+v; want a refusal with %q", result, want)
				}
				if f.reads != 0 || len(f.attempts) != 0 {
					t.Errorf("the host was read: %q", f.attempts)
				}
			})
		}
	}
}

func checkPrepared(t *testing.T, f *fakePreparer, req PrepareRequest, result PrepareResult, err error, test prepareCase) {
	t.Helper()
	if test.wantErr != "" {
		if err == nil || !strings.Contains(err.Error(), test.wantErr) {
			t.Fatalf("error = %v, want it to contain %q", err, test.wantErr)
		}
		var left *LeftBehindError
		if errors.As(err, &left) != test.wantLeft {
			t.Fatalf("error %v: LeftBehindError = %v, want %v", err, !test.wantLeft, test.wantLeft)
		}
		if left != nil && left.Path != req.Path {
			t.Errorf("LeftBehindError = %+v; want the path %s", left, req.Path)
		}
		if result.Created != test.wantLeft {
			t.Errorf("Created = %v with the error %v; want %v", result.Created, err, test.wantLeft)
		}
	} else if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	if result.Status != test.status() {
		t.Fatalf("Status = %q, want %q; reasons %q", result.Status, test.status(), result.Reasons)
	}
	// A directory left behind by an error was made; a case that expects
	// nothing made may leave the count out.
	wantCreated := test.wantCreated || test.wantLeft
	wantMade := test.wantMade
	if wantCreated && wantMade == 0 {
		wantMade = 1
	}
	if result.Created != wantCreated {
		t.Fatalf("Created = %v, want %v; reasons %q", result.Created, wantCreated, result.Reasons)
	}
	if result.Path != req.Path || result.UUID != req.UUID {
		t.Errorf("result = %+v; want path %s and UUID %s", result, req.Path, req.UUID)
	}
	// The device is reported once the rules of Check were passed.
	if test.wantStatus != "" && test.wantErr == "" && result.Device != "/dev/sdb1" {
		t.Errorf("Device = %q; want /dev/sdb1", result.Device)
	}
	// An error after the directory was made comes with a failed result.
	if test.wantErr != "" && test.wantLeft && result.Status != StatusFailed {
		t.Errorf("Status = %q with the error %v; want failed", result.Status, err)
	}
	// A cancellation stays recognisable through the error that reports the
	// directory left in place.
	if strings.Contains(test.wantErr, "context canceled") && !errors.Is(err, context.Canceled) {
		t.Errorf("error %v does not unwrap to context.Canceled", err)
	}
	if test.checkFstab {
		switch {
		case (result.InFstab == nil) != (test.wantFstab == nil), test.wantFstab != nil && *result.InFstab != *test.wantFstab:
			t.Errorf("InFstab = %v, want %v", result.InFstab, test.wantFstab)
		}
	}
	joined := strings.Join(result.Reasons, "\n")
	if test.wantReason != "" && !strings.Contains(joined, test.wantReason) {
		t.Errorf("reasons %q, want one to contain %q", result.Reasons, test.wantReason)
	}
	if test.wantCount > 0 && len(result.Reasons) != test.wantCount {
		t.Errorf("%d reasons %q, want %d", len(result.Reasons), result.Reasons, test.wantCount)
	}
	// A made directory is named as left in place by a failed verdict and by
	// nothing else; a taken one never is, and an error says it in its text.
	if left := strings.Contains(joined, "is left in place"); left != (result.Created && result.Status == StatusFailed && err == nil) {
		t.Errorf("reasons %q: \"is left in place\" = %v with Created = %v and status %q", result.Reasons, left, result.Created, result.Status)
	}
	if result.Created && result.Status != StatusCreated && result.Status != StatusFailed || !result.Created && result.Status == StatusCreated {
		t.Errorf("status %q with Created = %v: a made directory is reported as created, and only then", result.Status, result.Created)
	}
	// The write test ran exactly when a verdict of it is expected, and its
	// temporary file is closed whenever it was made.
	ran := result.Probe != nil
	if ran != (test.wantProbe || test.wantRefused) {
		t.Errorf("Probe = %+v; want the write test to have run = %v", result.Probe, test.wantProbe || test.wantRefused)
	}
	if ran && result.Probe.OK != test.wantProbe {
		t.Errorf("Probe = %+v; want OK = %v", result.Probe, test.wantProbe)
	}
	if f.probeOS.created != f.probeOS.fileClosed {
		t.Errorf("%d temporary files created, %d closed", f.probeOS.created, f.probeOS.fileClosed)
	}
	if wantEmpty := test.wantEmpty; wantEmpty != nil && (result.Empty == nil || *result.Empty != *wantEmpty) {
		t.Errorf("Empty = %v, want %v", result.Empty, *wantEmpty)
	}
	if test.wantEntries != nil && strings.Join(result.Entries, ",") != strings.Join(test.wantEntries, ",") {
		t.Errorf("Entries = %q, want %q", result.Entries, test.wantEntries)
	}
	// The entries are looked into exactly when Empty is reported: counted
	// without a limit and listed with one.
	if result.Empty == nil {
		if result.EntryCount != 0 || len(result.Entries) != 0 {
			t.Errorf("EntryCount = %d and Entries = %q without the directory being looked into", result.EntryCount, result.Entries)
		}
	} else if *result.Empty != (result.EntryCount == 0) || result.EntryCount < len(result.Entries) || len(result.Entries) > ListedEntries {
		t.Errorf("Empty = %v, EntryCount = %d, Entries = %q; inconsistent", result.Empty, result.EntryCount, result.Entries)
	}
	if test.wantEntryCount > 0 && result.EntryCount != test.wantEntryCount {
		t.Errorf("EntryCount = %d, want %d", result.EntryCount, test.wantEntryCount)
	}
	if test.wantReads > 0 && f.reads != test.wantReads {
		t.Errorf("%d reads of the host, want %d", f.reads, test.wantReads)
	}
	// The only change there is, is one directory named after the target.
	if len(f.changes) != wantMade {
		t.Errorf("changes %q; want %d directory made", f.changes, wantMade)
	}
	name := req.Path[strings.LastIndexByte(req.Path, '/')+1:]
	for _, change := range f.changes {
		if change != "mkdirat "+name {
			t.Errorf("change %q: a single directory named %q is the only change allowed", change, name)
		}
	}
	// Nothing is ever removed: a directory that was made is still there.
	if result.Created {
		if _, made := f.tree().dirs[req.Path]; !made {
			t.Errorf("the directory %s that was made is gone", req.Path)
		}
	}
	if f.opened != f.closed {
		t.Errorf("%d directories opened, %d closed: a descriptor leaked", f.opened, f.closed)
	}
}

// The steps in their order: the live checks, the bound root, the checks
// once more, the single change, the bound directory, the checks after it,
// and the write test with its re-checks before and after the write.
func TestPrepareOrderOfSteps(t *testing.T) {
	f, req := prepareStand(t, ModeCreateNew)
	result, err := prepareWith(context.Background(), req, f)
	if err != nil || result.Status != StatusCreated {
		t.Fatalf("Prepare = %+v, %v; want created", result, err)
	}
	want := []string{
		"read", // the live checks before any change
		"openParent /mnt/test",
		"read",                // once more, right before the change
		"stillName /mnt/test", // the bound root is still the directory at its name
		"mkdirat git",         // the only change
		"stillName /mnt/test", // and still is
		"openat /mnt/test/git",
		"stillName /mnt/test/git", // the name leads to the directory that was made
		"entries /mnt/test/git",
		"read",                    // the checks after the directory is there
		"stillName /mnt/test/git", // the write test: before the write
		"stillName /mnt/test/git", // and after it
		"entries /mnt/test/git",   // final check after the probe
	}
	if got := strings.Join(f.attempts, "\n"); got != strings.Join(want, "\n") {
		t.Errorf("steps:\n%s\nwant:\n%s", got, strings.Join(want, "\n"))
	}
	if f.probeOS.created != 1 || f.probeOS.fileClosed != 1 {
		t.Errorf("%d temporary files created, %d closed; want 1, 1", f.probeOS.created, f.probeOS.fileClosed)
	}
}

// A taken directory is looked into before anything is written: without the
// confirmation the write test does not run, and the directory is as it was.
func TestPrepareConfirmationWritesNothing(t *testing.T) {
	f, req := prepareStand(t, ModeCreateNew)
	f.target("README.md", ".hidden")
	req.Mode = ModeSelectExisting
	result, err := prepareWith(context.Background(), req, f)
	if err != nil || result.Status != StatusConfirmation {
		t.Fatalf("Prepare = %+v, %v; want confirmation", result, err)
	}
	want := []string{"read", "openParent /mnt/test", "openat /mnt/test/git", "stillName /mnt/test/git", "entries /mnt/test/git"}
	if got := strings.Join(f.attempts, "\n"); got != strings.Join(want, "\n") {
		t.Errorf("steps:\n%s\nwant:\n%s", got, strings.Join(want, "\n"))
	}
	if f.probeOS.created != 0 || len(f.changes) != 0 || result.Probe != nil {
		t.Errorf("something was written: %d temporary files, changes %q, probe %+v", f.probeOS.created, f.changes, result.Probe)
	}
	if got := f.tree().dirs["/mnt/test/git"]; len(got) != 2 || !slices.Contains(got, ".hidden") {
		t.Errorf("the directory was changed: %q", got)
	}
}

// Two preparations cannot both check the host and make a directory at the
// same time: the reads of the host never overlap.
func TestPrepareIsSerialized(t *testing.T) {
	shared := &overlapCounter{}
	var group sync.WaitGroup
	for i := 0; i < 4; i++ {
		f, req := prepareStand(t, ModeCreateNew)
		f.readDelay, f.overlap = 20*time.Millisecond, shared
		group.Add(1)
		go func() {
			defer group.Done()
			result, err := prepareWith(context.Background(), req, f)
			if err != nil || result.Status != StatusCreated || len(f.changes) != 1 {
				t.Errorf("Prepare = %+v, %v, changes %q; want one directory made", result, err, f.changes)
			}
		}()
	}
	group.Wait()
	if shared.max != 1 {
		t.Errorf("%d reads of the host ran at the same time; want 1", shared.max)
	}
}

func TestPrepareRefusesEarly(t *testing.T) {
	f, req := prepareStand(t, ModeCreateNew)
	if _, err := prepareWith(nil, req, f); err == nil {
		t.Errorf("Prepare with a nil context returned no error")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := prepareWith(ctx, req, f); !errors.Is(err, context.Canceled) {
		t.Errorf("Prepare with a cancelled context error = %v, want context.Canceled", err)
	}
	f.unsup = true
	if _, err := prepareWith(context.Background(), req, f); !errors.Is(err, ErrUnsupported) {
		t.Errorf("Prepare on an unsupported system error = %v, want ErrUnsupported", err)
	}
	// The system comes before the rules: an unknown mode is not even looked at.
	req.Mode = "force"
	if _, err := prepareWith(context.Background(), req, f); !errors.Is(err, ErrUnsupported) {
		t.Errorf("Prepare on an unsupported system error = %v, want ErrUnsupported", err)
	}
	if len(f.attempts) != 0 || len(f.changes) != 0 {
		t.Errorf("the host was touched: %q, %q", f.attempts, f.changes)
	}
}

func TestPrepareModeKnown(t *testing.T) {
	for mode, want := range map[Mode]bool{
		ModeCreateNew: true, ModeSelectExisting: true, ModeScheduledNew: true,
		"": false, "force": false, "Create-New": false, "create": false, "select": false, "scheduled": false,
	} {
		if got := mode.known(); got != want {
			t.Errorf("Mode(%q).known() = %v, want %v", mode, got, want)
		}
	}
}

func TestPrepareRejectsLateEntry(t *testing.T) {
	for _, mode := range []Mode{ModeScheduledNew, ModeCreateNew, ModeSelectExisting} {
		t.Run(string(mode), func(t *testing.T) {
			f, r := prepareStand(t, mode)
			read := 3
			if mode == ModeSelectExisting {
				read = 2
				f.tree().dirs[r.Path] = []string{}
				f.inodeOf(r.Path)
			}
			f.beforeRead = map[int]func(){read: func() { f.tree().dirs[r.Path] = []string{".late"} }}
			got, e := prepareWith(context.Background(), r, f)
			if e != nil || got.Status != StatusFailed || got.EntryCount != 1 || got.Empty == nil || *got.Empty || !slices.Equal(got.Entries, []string{".late"}) || got.Created != (mode != ModeSelectExisting) {
				t.Fatalf("late entry: %+v, %v", got, e)
			}
		})
	}
}
func TestPrepareClosesDirectoriesOnCancellation(t *testing.T) {
	f, r := prepareStand(t, ModeScheduledNew)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f.afterMkdir = cancel
	got, err := prepareWith(ctx, r, f)
	if !errors.Is(err, context.Canceled) || !got.Created || f.opened != f.closed {
		t.Errorf("created %v, err %v, opened %d closed %d", got.Created, err, f.opened, f.closed)
	}
}
