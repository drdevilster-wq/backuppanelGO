package smbsource

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// The fake host of the tests: a directory tree in memory, a mount table
// and a mount.cifs that does what the test tells it. The Session computes
// its paths with filepath.Join; the fake resolves them by their components,
// so the tests run on every system.

const fakeDevice = "0:1" // the device of the directories of the host
const fakeOwner = 1000   // the effective user of the fake service

// fakeNode is a directory, a file or a symbolic link of the fake host.
type fakeNode struct {
	dir      bool
	link     bool
	mode     fs.FileMode
	owner    int
	children map[string]*fakeNode
	data     string
	id       string // the identity of the node
	device   string // the device the directory is seen on
}

// fakeMount is what the fake host has mounted at a point.
type fakeMount struct {
	id, device, root, fstype, source, options, super string
}

// fakeRun is one call of mount.cifs.
type fakeRun struct {
	path string
	args []string
	env  []string
}

// fakeDir is a bound directory of the fake host.
type fakeDir struct {
	f       *fakeSystem
	path    string
	node    *fakeNode
	closed  bool
	counted bool // opened by openBase, which counts the open directories
}

type fakeSystem struct {
	unsupported  bool
	helperPath   string
	helperErr    error
	owner        int
	basePath     string
	root         *fakeNode
	mounts       map[string]*fakeMount // by mount point
	mountedOn    map[string]*fakeNode  // the directory a mount landed on
	tableDelay   time.Duration         // how long reading the mount table takes
	mountOnOK    bool                  // a helper that ends with status 0 has mounted
	noDevice     bool                  // the mount point keeps showing the device of the host
	shape        func(mount *fakeMount)
	unmountErr   error
	tableErr     error
	removeErr    error            // the credentials file cannot be unlinked
	writeErr     error            // the credentials file cannot be written
	openErrs     map[string]error // a directory of that name cannot be opened
	statErrs     map[string]error // a directory of that name cannot be inspected
	rmdirErrs    map[string]error // an empty directory of that name cannot be removed
	unmountKeeps bool             // the unmount reports success and leaves the mount
	duplicate    bool             // the mount table lists one mount twice
	duplicateAt  string
	runHook      func(ctx context.Context, f *fakeSystem, args []string) (utilityOutput, error)
	out          utilityOutput
	runs         []fakeRun
	unmounts     []string
	tableReads   int
	log          []string
	open         int
	next         int
}

func newFake(base string) *fakeSystem {
	f := &fakeSystem{
		helperPath: "/sbin/mount.cifs", owner: fakeOwner, basePath: base,
		root:      &fakeNode{dir: true, mode: 0o755, owner: 0, children: map[string]*fakeNode{}, id: "n0", device: fakeDevice},
		mounts:    map[string]*fakeMount{},
		mountedOn: map[string]*fakeNode{},
	}
	f.out = utilityOutput{}
	return f
}

func (f *fakeSystem) newID() string {
	f.next++
	return fmt.Sprintf("n%d", f.next)
}

// components is the path as the fake resolves it: its components, without
// the root and the drive.
func components(path string) []string {
	var parts []string
	for _, c := range strings.FieldsFunc(path, func(r rune) bool { return r == '/' || r == '\\' }) {
		if strings.HasSuffix(c, ":") {
			continue
		}
		parts = append(parts, c)
	}
	return parts
}

// nodeAt is the node a path names, or nil.
func (f *fakeSystem) nodeAt(path string) *fakeNode {
	node := f.root
	for _, c := range components(path) {
		if node == nil || node.children == nil {
			return nil
		}
		node = node.children[c]
	}
	return node
}

// make is a node made by the test along a path, with the last component
// created as told; missing directories before it are made as 0700.
func (f *fakeSystem) make(path string, mode fs.FileMode, owner int, kind string) *fakeNode {
	parts := components(path)
	node := f.root
	for i, c := range parts {
		child, ok := node.children[c]
		if !ok {
			child = &fakeNode{id: f.newID(), device: fakeDevice, owner: owner, children: map[string]*fakeNode{}}
			if i == len(parts)-1 {
				switch kind {
				case "link":
					child.link = true
				case "file":
					child.mode = 0o644
				default:
					child.dir = true
					child.mode = mode
				}
			} else {
				child.dir, child.mode, child.owner = true, 0o700, owner
			}
			node.children[c] = child
		}
		node = child
	}
	return node
}

func (f *fakeSystem) supported() error {
	if f.unsupported {
		return ErrUnsupported
	}
	return nil
}

func (f *fakeSystem) helper(name string) (string, error) {
	if f.helperErr != nil {
		return "", f.helperErr
	}
	if f.helperPath == "" {
		return "", fmt.Errorf("%s not found in PATH; the SMB source needs cifs-utils", name)
	}
	return f.helperPath, nil
}

func (f *fakeSystem) openBase(path string) (bound, error) {
	f.log = append(f.log, "base")
	if err := f.supported(); err != nil {
		return nil, err
	}
	parts := components(path)
	node := f.root
	for i, c := range parts {
		child, ok := node.children[c]
		if !ok {
			child = &fakeNode{dir: true, mode: 0o700, owner: f.owner, children: map[string]*fakeNode{}, id: f.newID(), device: fakeDevice}
			node.children[c] = child
		}
		if child.link {
			return nil, fmt.Errorf("/%s is a symbolic link", strings.Join(parts[:i+1], "/"))
		}
		if !child.dir {
			return nil, fmt.Errorf("/%s is not a directory", strings.Join(parts[:i+1], "/"))
		}
		node = child
	}
	if node.owner != f.owner {
		return nil, fmt.Errorf("%s is owned by uid %d and not by the service user, uid %d", path, node.owner, f.owner)
	}
	if node.mode.Perm() != 0o700 {
		return nil, fmt.Errorf("%s has mode %04o; it must be 0700: it holds the credentials files", path, node.mode.Perm())
	}
	f.open++
	return &fakeDir{f: f, path: path, node: node, counted: true}, nil
}

func (f *fakeSystem) readMounts(file string) ([]mountEntry, error) {
	f.tableReads++
	f.log = append(f.log, "table")
	if f.tableDelay > 0 {
		time.Sleep(f.tableDelay)
	}
	if f.tableErr != nil {
		return nil, f.tableErr
	}
	lines := []string{"1 0 0:1 / / rw,relatime shared:1 - ext4 /dev/sda1 rw", "25 1 0:22 / /run rw,nosuid,nodev,noexec,relatime shared:5 - tmpfs tmpfs rw"}
	points := make([]string, 0, len(f.mounts))
	for point := range f.mounts {
		points = append(points, point)
	}
	sort.Strings(points)
	for _, point := range points {
		m := f.mounts[point]
		line := fmt.Sprintf("%s 25 %s / %s %s shared:7 - %s %s %s", m.id, m.device, escapePoint(point), m.options, m.fstype, escapePoint(m.source), m.super)
		if m.root != "" {
			line = fmt.Sprintf("%s 25 %s %s %s %s shared:7 - %s %s %s", m.id, m.device, escapePoint(m.root), escapePoint(point), m.options, m.fstype, escapePoint(m.source), m.super)
		}
		lines = append(lines, line)
		if f.duplicate && point == f.duplicateAt {
			lines = append(lines, line)
		}
	}
	return parseMountinfo([]byte(strings.Join(lines, "\n") + "\n"))
}

// escapePoint is the path as the mount table writes it: a space as \040, a
// backslash as \134, so that what the parser reads back is the path the
// host uses, whichever its separator is.
func escapePoint(path string) string {
	return strings.NewReplacer(`\`, `\134`, " ", `\040`).Replace(path)
}

func (f *fakeSystem) unmount(point string) error {
	f.unmounts = append(f.unmounts, point)
	f.log = append(f.log, "unmount")
	if f.unmountErr != nil {
		return f.unmountErr
	}
	if f.unmountKeeps {
		return nil
	}
	if _, ok := f.mounts[point]; !ok {
		return errors.New("not a mount point")
	}
	delete(f.mounts, point)
	if node := f.mountedOn[point]; node != nil {
		node.device = fakeDevice
	}
	return nil
}

func (f *fakeSystem) run(ctx context.Context, path string, args, env []string) (utilityOutput, error) {
	f.runs = append(f.runs, fakeRun{path: path, args: args, env: env})
	f.log = append(f.log, "run")
	if f.runHook != nil {
		return f.runHook(ctx, f, args)
	}
	if f.helperErr != nil {
		return utilityOutput{}, f.helperErr
	}
	if f.out.Status == 0 && f.mountOnOK {
		f.mountAt(args[1], args[0])
	}
	return f.out, nil
}

// mountAt is what a successful mount.cifs leaves on the host: a cifs mount
// at the point, and the mount point seen on its device.
func (f *fakeSystem) mountAt(point, source string) *fakeMount {
	f.next++
	mount := &fakeMount{
		id: fmt.Sprintf("%d", 40+f.next), device: fmt.Sprintf("0:%d", 50+f.next), fstype: "cifs", source: source,
		options: "ro,nosuid,nodev,noexec,relatime",
		super:   "ro,vers=3.1.1,cache=strict,username=backupuser,uid=0,noforceuid,gid=0,noforcegid,addr=" + strings.TrimPrefix(source, "//") + ",file_mode=0755,dir_mode=0755,soft,nounix,serverino,mfsymlinks,noperm,rsize=4194304,wsize=4194304,echo_interval=60,actimeo=1",
	}
	if f.shape != nil {
		f.shape(mount)
	}
	f.mounts[point] = mount
	if node := f.nodeAt(point); node != nil {
		f.mountedOn[point] = node
		if !f.noDevice {
			node.device = mount.device
		}
	}
	return mount
}

// failOf is the error a test arranged for a directory: by its name, or by
// "<op>" for every directory of an operation.
func (f *fakeSystem) failOf(errs map[string]error, name string) error {
	if err, ok := errs[name]; ok {
		return err
	}
	if strings.HasPrefix(name, operationPrefix) {
		return errs["<op>"]
	}
	return nil
}

func (d *fakeDir) name() string { return d.path }

func (d *fakeDir) identity() (string, error) {
	if d.node.link {
		return "", errors.New("a symbolic link")
	}
	if err := d.f.failOf(d.f.statErrs, filepath.Base(d.path)); err != nil {
		return "", err
	}
	return d.node.id, nil
}

// device is the device the directory is seen on.
func (d *fakeDir) device() (string, error) {
	if err := d.f.failOf(d.f.statErrs, filepath.Base(d.path)); err != nil {
		return "", err
	}
	return d.node.device, nil
}

func (d *fakeDir) entries() ([]string, error) {
	if err := d.f.failOf(d.f.statErrs, filepath.Base(d.path)); err != nil {
		return nil, err
	}
	if !d.node.dir {
		return nil, errors.New("not a directory")
	}
	names := make([]string, 0, len(d.node.children))
	for name := range d.node.children {
		names = append(names, name)
	}
	sort.Strings(names)
	return names, nil
}

func (d *fakeDir) directory(name string) (bound, error) {
	if err := d.f.failOf(d.f.openErrs, name); err != nil {
		return nil, err
	}
	child, ok := d.node.children[name]
	if !ok {
		return nil, &fs.PathError{Op: "openat", Path: d.path + "/" + name, Err: fs.ErrNotExist}
	}
	if child.link {
		return nil, &fs.PathError{Op: "openat", Path: d.path + "/" + name, Err: errors.New("too many levels of symbolic links")}
	}
	if !child.dir {
		return nil, &fs.PathError{Op: "openat", Path: d.path + "/" + name, Err: errors.New("not a directory")}
	}
	return &fakeDir{f: d.f, path: filepath.Join(d.path, name), node: child}, nil
}

func (d *fakeDir) makeDirectory(name string, mode fs.FileMode) (bound, error) {
	if _, ok := d.node.children[name]; ok {
		return nil, &fs.PathError{Op: "mkdirat", Path: d.path + "/" + name, Err: fs.ErrExist}
	}
	child := &fakeNode{dir: true, mode: mode, owner: d.f.owner, children: map[string]*fakeNode{}, id: d.f.newID(), device: fakeDevice}
	d.node.children[name] = child
	d.f.log = append(d.f.log, "mkdir:"+name)
	return &fakeDir{f: d.f, path: filepath.Join(d.path, name), node: child}, nil
}

func (d *fakeDir) writeFile(name string, data []byte, mode fs.FileMode) error {
	if d.f.writeErr != nil {
		return d.f.writeErr
	}
	if _, ok := d.node.children[name]; ok {
		return &fs.PathError{Op: "create", Path: d.path + "/" + name, Err: fs.ErrExist}
	}
	d.node.children[name] = &fakeNode{mode: mode, owner: d.f.owner, data: string(data), id: d.f.newID()}
	d.f.log = append(d.f.log, "write:"+name)
	return nil
}

func (d *fakeDir) remove(name string) error {
	if d.f.removeErr != nil {
		return d.f.removeErr
	}
	if _, ok := d.node.children[name]; !ok {
		return &fs.PathError{Op: "unlinkat", Path: d.path + "/" + name, Err: fs.ErrNotExist}
	}
	delete(d.node.children, name)
	d.f.log = append(d.f.log, "remove:"+name)
	return nil
}

func (d *fakeDir) removeDirectory(name string) error {
	if err := d.f.failOf(d.f.rmdirErrs, name); err != nil {
		return err
	}
	child, ok := d.node.children[name]
	if !ok {
		return &fs.PathError{Op: "unlinkat", Path: d.path + "/" + name, Err: fs.ErrNotExist}
	}
	if !child.dir || len(child.children) != 0 {
		return &fs.PathError{Op: "unlinkat", Path: d.path + "/" + name, Err: errors.New("directory not empty")}
	}
	delete(d.node.children, name)
	d.f.log = append(d.f.log, "rmdir:"+name)
	return nil
}

func (d *fakeDir) close() error {
	if d.closed {
		return nil
	}
	d.closed = true
	if d.counted {
		d.f.open--
	}
	return nil
}

var _ system = (*fakeSystem)(nil)
var _ bound = (*fakeDir)(nil)
