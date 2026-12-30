//go:build linux

package target

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
)

// The real Linux layer, exercised inside t.TempDir() only. Nothing is
// mounted: the rules see the synthetic host of the review cases, and the
// directories, the descriptors and the write test are real.

// openTempParent binds base the way the root of the disk is bound.
func openTempParent(t *testing.T, base string) *linuxDirectory {
	t.Helper()
	opened, err := hostPreparer().openParent(base)
	if err != nil {
		t.Fatalf("openParent: %v", err)
	}
	dir := opened.(*linuxDirectory)
	t.Cleanup(func() { _ = dir.close() })
	return dir
}

// tempNames lists the names in a real directory, sorted, hidden ones
// included.
func tempNames(t *testing.T, dir string) []string {
	t.Helper()
	items, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("ReadDir(%s): %v", dir, err)
	}
	names := make([]string, len(items))
	for i, item := range items {
		names[i] = item.Name()
	}
	slices.Sort(names)
	return names
}

func TestLinuxPreparerSupported(t *testing.T) {
	if err := hostPreparer().supported(); err != nil {
		t.Fatalf("supported = %v on Linux", err)
	}
}

func TestLinuxMakeSubdirectory(t *testing.T) {
	base := t.TempDir()
	parent := openTempParent(t, base)
	if err := parent.makeSubdirectory("new"); err != nil {
		t.Fatalf("makeSubdirectory: %v", err)
	}
	info, err := os.Stat(filepath.Join(base, "new"))
	if err != nil || !info.IsDir() {
		t.Fatalf("the directory was not made: %v, %v", info, err)
	}
	// The mode is the one asked for, narrowed by the umask of the process
	// and by nothing else: no permission is changed afterwards.
	umask := syscall.Umask(0)
	syscall.Umask(umask)
	if want := fs.FileMode(DirectoryMode) &^ fs.FileMode(umask); info.Mode().Perm() != want {
		t.Errorf("mode = %o, want %o", info.Mode().Perm(), want)
	}
	// A name that is taken is EEXIST whatever it is, and a symbolic link is
	// not followed: nothing is made where it points.
	if err := parent.makeSubdirectory("new"); !errors.Is(err, fs.ErrExist) {
		t.Errorf("makeSubdirectory twice error = %v, want EEXIST", err)
	}
	if err := os.WriteFile(filepath.Join(base, "file"), []byte("x"), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}
	if err := parent.makeSubdirectory("file"); !errors.Is(err, fs.ErrExist) {
		t.Errorf("makeSubdirectory over a file error = %v, want EEXIST", err)
	}
	other := t.TempDir()
	want := []string{"file", "new", "second"}
	if err := os.Symlink(other, filepath.Join(base, "link")); err == nil {
		want = append(want, "link")
		if err := parent.makeSubdirectory("link"); !errors.Is(err, fs.ErrExist) {
			t.Errorf("makeSubdirectory over a symbolic link error = %v, want EEXIST", err)
		}
		if names := tempNames(t, other); len(names) != 0 {
			t.Errorf("the symbolic link was followed: %q made in it", names)
		}
	} else {
		t.Logf("symlinks are not permitted here: %v", err)
	}
	slices.Sort(want)
	// The descriptor is what counts: after the parent was renamed, the name
	// is still looked up in that very directory.
	moved := base + "-moved"
	t.Cleanup(func() { _ = os.RemoveAll(moved) })
	if err := os.Rename(base, moved); err != nil {
		t.Fatalf("rename: %v", err)
	}
	if err := parent.makeSubdirectory("second"); err != nil {
		t.Fatalf("makeSubdirectory through the renamed parent: %v", err)
	}
	if _, err := os.Stat(filepath.Join(base, "second")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the directory was made at the old name: %v", err)
	}
	if names := tempNames(t, moved); strings.Join(names, ",") != strings.Join(want, ",") {
		t.Errorf("the directory holds %q; want %q and nothing else", names, want)
	}
}

func TestLinuxOpenSubdirectory(t *testing.T) {
	base := t.TempDir()
	parent := openTempParent(t, base)
	inner := filepath.Join(base, "inner")
	if err := os.Mkdir(inner, 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(base, "file"), []byte("x"), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}
	if err := os.Symlink(inner, filepath.Join(base, "link")); err != nil {
		t.Skipf("symlinks are not permitted here: %v", err)
	}
	opened, err := parent.openSubdirectory("inner")
	if err != nil {
		t.Fatalf("openSubdirectory: %v", err)
	}
	defer opened.close()
	if names, err := opened.entries(); err != nil || len(names) != 0 {
		t.Errorf("entries = %q, %v; want none", names, err)
	}
	// A symbolic link is not followed, a file is not a directory, and a
	// missing name is missing: three different answers.
	if _, err := parent.openSubdirectory("link"); !errors.Is(err, syscall.ELOOP) && !errors.Is(err, syscall.ENOTDIR) {
		t.Errorf("openSubdirectory(symlink) error = %v, want ELOOP or ENOTDIR", err)
	}
	if _, err := parent.openSubdirectory("file"); !errors.Is(err, syscall.ENOTDIR) {
		t.Errorf("openSubdirectory(file) error = %v, want ENOTDIR", err)
	}
	if _, err := parent.openSubdirectory("missing"); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("openSubdirectory(missing) error = %v, want ENOENT", err)
	}
	// The parent is bound by its descriptor: renamed, it still opens its
	// inner directory, while its former name no longer leads to it.
	moved := base + "-moved"
	t.Cleanup(func() { _ = os.RemoveAll(moved) })
	if err := os.Rename(base, moved); err != nil {
		t.Fatalf("rename: %v", err)
	}
	if again, err := parent.openSubdirectory("inner"); err != nil {
		t.Errorf("openSubdirectory through the renamed parent: %v", err)
	} else {
		again.close()
	}
	if same, err := parent.stillName(base); err == nil && same {
		t.Errorf("stillName(old name) = true; the former name must not lead to the bound directory any more")
	}
	if same, err := parent.stillName(moved); err != nil || !same {
		t.Errorf("stillName(new name) = %v, %v; want true: the bound directory", same, err)
	}
	if same, err := opened.stillName(filepath.Join(moved, "inner")); err != nil || !same {
		t.Errorf("stillName of the inner directory = %v, %v; want true", same, err)
	}
}

func TestLinuxDirectoryEntries(t *testing.T) {
	base := t.TempDir()
	parent := openTempParent(t, base)
	if names, err := parent.entries(); err != nil || len(names) != 0 {
		t.Fatalf("entries of the empty directory = %q, %v; want none", names, err)
	}
	if err := os.WriteFile(filepath.Join(base, ".hidden"), []byte("x"), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}
	if err := os.Mkdir(filepath.Join(base, "dir"), 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.Symlink("dir", filepath.Join(base, "link")); err != nil {
		t.Skipf("symlinks are not permitted here: %v", err)
	}
	// Every entry counts, hidden ones included, and "." and ".." are not
	// entries; the listing starts again from the first entry.
	names, err := parent.entries()
	if err != nil || len(names) != 3 {
		t.Fatalf("entries = %q, %v; want three", names, err)
	}
	slices.Sort(names)
	if strings.Join(names, ",") != ".hidden,dir,link" {
		t.Errorf("entries = %q; want .hidden, dir and link", names)
	}
	if again, err := parent.entries(); err != nil || len(again) != 3 {
		t.Errorf("a second listing = %q, %v; want the same three", again, err)
	}
}

// linuxHybrid runs the real Linux layer inside a temporary directory that
// stands for the root of the disk, /mnt/test: the rules see the synthetic
// host of the review cases, and the directories, the descriptors and the
// write test are real.
type linuxHybrid struct {
	fakePreparer
	base string
}

func (h *linuxHybrid) openParent(mountPoint string) (prepareDirectory, error) {
	h.attempts = append(h.attempts, "openParent "+mountPoint)
	if h.openErr != nil {
		return nil, h.openErr
	}
	dir, err := hostPreparer().openParent(h.base)
	if err != nil {
		return nil, err
	}
	return &hybridDirectory{prepareDirectory: dir, f: &h.fakePreparer, base: h.base, logical: mountPoint}, nil
}

func (h *linuxHybrid) probe() probeOS { return linuxProbe{} }

// hybridDirectory is a real bound directory that answers to the logical
// names of the rules.
type hybridDirectory struct {
	prepareDirectory
	f       *fakePreparer
	base    string // the real directory that stands for /mnt/test
	logical string // the name the rules know this directory by
}

// realName is the name in the temporary directory of a logical one: /mnt
// and /mnt/test are the base itself, /mnt/test/<x> is <base>/<x>, and
// everything above is itself.
func realName(base, name string) string {
	switch name {
	case "/mnt", "/mnt/test":
		return base
	}
	return base + strings.TrimPrefix(name, "/mnt/test")
}

func (d *hybridDirectory) makeSubdirectory(name string) error {
	d.f.attempts = append(d.f.attempts, "mkdirat "+name)
	if d.f.beforeMkdir != nil {
		d.f.beforeMkdir()
	}
	if err := d.prepareDirectory.makeSubdirectory(name); err != nil {
		return err
	}
	d.f.changes = append(d.f.changes, "mkdirat "+name)
	if d.f.afterMkdir != nil {
		d.f.afterMkdir()
	}
	return nil
}

func (d *hybridDirectory) openSubdirectory(name string) (prepareDirectory, error) {
	logical := d.logical + "/" + name
	d.f.attempts = append(d.f.attempts, "openat "+logical)
	child, err := d.prepareDirectory.openSubdirectory(name)
	if err != nil {
		return nil, err
	}
	if d.f.afterOpen != nil {
		d.f.afterOpen()
	}
	return &hybridDirectory{prepareDirectory: child, f: d.f, base: d.base, logical: logical}, nil
}

func (d *hybridDirectory) entries() ([]string, error) {
	d.f.attempts = append(d.f.attempts, "entries "+d.logical)
	return d.prepareDirectory.entries()
}

func (d *hybridDirectory) stillName(name string) (bool, error) {
	d.f.attempts = append(d.f.attempts, "stillName "+name)
	return d.prepareDirectory.stillName(realName(d.base, name))
}

// prefixFS is the real tree under base, read under the logical names.
type prefixFS struct{ base string }

func (p prefixFS) Lstat(name string) (entry, error) { return osFS{}.Lstat(realName(p.base, name)) }

func (p prefixFS) Entries(name string) ([]string, error) {
	return osFS{}.Entries(realName(p.base, name))
}

var _ fileSystem = prefixFS{}

// hybridStand is prepareStand with the real Linux layer: the base directory
// stands for /mnt/test, holds the datastore PBS_ALL and the job git-old as
// empty directories, and lies on the device the disk is said to be on.
func hybridStand(t *testing.T, mode Mode) (*linuxHybrid, PrepareRequest, string) {
	t.Helper()
	f, req := prepareStand(t, mode)
	base := t.TempDir()
	for _, name := range []string{"PBS_ALL", "git-old"} {
		if err := os.Mkdir(filepath.Join(base, name), 0o700); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
	}
	device, err := statDevice(base)
	if err != nil {
		t.Fatalf("statDevice: %v", err)
	}
	h := &linuxHybrid{fakePreparer: *f, base: base}
	h.src.fs = prefixFS{base: base}
	h.src.deviceID = func(string) (string, error) { return device.String(), nil }
	h.src.stat = func(string) (devID, error) { return device, nil }
	h.src.mounts = mustMounts(t, rootLine, mountLine("36", "25", device.String(), "/", "/mnt/test", "ext4", "/dev/sdb1"))
	return h, req, base
}

// skipWithoutTmpFile reports a write test that could not run on this
// filesystem, which is not what these tests are about.
func skipWithoutTmpFile(t *testing.T, result PrepareResult) {
	t.Helper()
	if result.Probe != nil && !result.Probe.OK &&
		strings.Contains(strings.Join(result.Probe.Reasons, " "), ErrUnsupported.Error()) {
		t.Skipf("O_TMPFILE is not supported on this filesystem: %q", result.Reasons)
	}
}

func TestLinuxPrepareCreatesDirectory(t *testing.T) {
	h, req, base := hybridStand(t, ModeCreateNew)
	result, err := prepareWith(context.Background(), req, h)
	skipWithoutTmpFile(t, result)
	if err != nil || result.Status != StatusCreated || !result.Created || result.Empty == nil || !*result.Empty {
		t.Fatalf("Prepare = %+v, %v; want the directory created, empty and writable", result, err)
	}
	// Exactly one directory was made, it is empty, and it is the only thing
	// that was added: the write test left nothing behind.
	if names := tempNames(t, base); strings.Join(names, ",") != "PBS_ALL,git,git-old" {
		t.Errorf("the root of the disk holds %q; want PBS_ALL, git-old and git", names)
	}
	target := filepath.Join(base, "git")
	if names := tempNames(t, target); len(names) != 0 {
		t.Errorf("the write test left %q behind", names)
	}
	// Every step went through the real descriptors, in the order of the rules.
	want := []string{
		"read", "openParent /mnt/test", "read", "stillName /mnt/test", "mkdirat git", "stillName /mnt/test",
		"openat /mnt/test/git", "stillName /mnt/test/git", "entries /mnt/test/git", "read",
		"stillName /mnt/test/git", "stillName /mnt/test/git", "entries /mnt/test/git",
	}
	if got := strings.Join(h.attempts, "|"); got != strings.Join(want, "|") {
		t.Errorf("steps:\n%s\nwant:\n%s", strings.ReplaceAll(got, "|", "\n"), strings.Join(want, "\n"))
	}
	if changes := strings.Join(h.changes, ","); changes != "mkdirat git" {
		t.Errorf("changes = %q; want mkdirat git only", changes)
	}
	// The same name in the hands of a second job is refused and never adopted.
	again, req2, base2 := hybridStand(t, ModeCreateNew)
	if err := os.Mkdir(filepath.Join(base2, "git"), 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	second, err := prepareWith(context.Background(), req2, again)
	if err != nil || second.Status != StatusRefused || !strings.Contains(strings.Join(second.Reasons, " "), "never adopts") || second.Created {
		t.Errorf("Prepare over the made directory = %+v, %v; want a refusal", second, err)
	}
	if len(again.changes) != 0 {
		t.Errorf("the second call changed the host: %q", again.changes)
	}
	if names := tempNames(t, base2); strings.Join(names, ",") != "PBS_ALL,git,git-old" {
		t.Errorf("the root of the disk holds %q; want PBS_ALL, git and git-old", names)
	}
}

func TestLinuxPrepareSelectsExistingDirectory(t *testing.T) {
	// A hidden file alone makes the directory non-empty: nothing is written
	// until the risk is confirmed.
	h, req, base := hybridStand(t, ModeSelectExisting)
	target := filepath.Join(base, "git")
	if err := os.Mkdir(target, 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	hidden := filepath.Join(target, ".hidden")
	if err := os.WriteFile(hidden, []byte("keep me"), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}
	result, err := prepareWith(context.Background(), req, h)
	if err != nil || result.Status != StatusConfirmation || result.Created || result.Probe != nil {
		t.Fatalf("Prepare = %+v, %v; want the confirmation of the mirroring risk and nothing written", result, err)
	}
	if entries := strings.Join(result.Entries, ","); entries != ".hidden" {
		t.Errorf("Entries = %q; want .hidden", result.Entries)
	}
	if h.probeOS.created != 0 || len(h.changes) != 0 || strings.Contains(strings.Join(h.attempts, "|"), "mkdirat") {
		t.Errorf("something was made or written: %q, %q", h.changes, h.attempts)
	}
	// Once confirmed, the directory is taken as it is and the write test
	// proves it writable; the file is still there, and nothing else is.
	h, req, base = hybridStand(t, ModeSelectExisting)
	target = filepath.Join(base, "git")
	if err := os.Mkdir(target, 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(target, ".hidden"), []byte("keep me"), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}
	req.ConfirmMirrorRisk = true
	result, err = prepareWith(context.Background(), req, h)
	skipWithoutTmpFile(t, result)
	if err != nil || result.Status != StatusSelected || result.Created || result.Empty == nil || *result.Empty {
		t.Fatalf("Prepare = %+v, %v; want the directory selected with its file", result, err)
	}
	if names := tempNames(t, target); strings.Join(names, ",") != ".hidden" {
		t.Errorf("the directory holds %q; want .hidden only", names)
	}
	if content, err := os.ReadFile(filepath.Join(target, ".hidden")); err != nil || string(content) != "keep me" {
		t.Errorf("the file was changed: %q, %v", content, err)
	}
	if len(h.changes) != 0 {
		t.Errorf("the existing directory was made: %q", h.changes)
	}
}

func TestLinuxPrepareRefusesExistingDirectoryForSchedule(t *testing.T) {
	h, req, base := hybridStand(t, ModeScheduledNew)
	if err := os.Mkdir(filepath.Join(base, "git"), 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	req.ConfirmMirrorRisk = true
	result, err := prepareWith(context.Background(), req, h)
	if err != nil || result.Status != StatusRefused || result.Created || !strings.Contains(strings.Join(result.Reasons, " "), "whatever is confirmed") {
		t.Fatalf("Prepare = %+v, %v; want a refusal whatever is confirmed", result, err)
	}
	if names := tempNames(t, base); strings.Join(names, ",") != "PBS_ALL,git,git-old" || len(h.changes) != 0 {
		t.Errorf("the host was changed: %q, %q", names, h.changes)
	}
}

func TestLinuxPrepareNeverAdoptsDirectoryThatAppeared(t *testing.T) {
	// The real mkdirat(2) answers EEXIST for a directory that appeared right
	// before it; it is not adopted and not removed.
	h, req, base := hybridStand(t, ModeCreateNew)
	h.beforeMkdir = func() {
		if err := os.Mkdir(filepath.Join(base, "git"), 0o700); err != nil {
			t.Errorf("mkdir of the late directory: %v", err)
		}
	}
	result, err := prepareWith(context.Background(), req, h)
	if err != nil || result.Status != StatusRefused || result.Created || !strings.Contains(strings.Join(result.Reasons, " "), "appeared before it could be made") {
		t.Fatalf("Prepare = %+v, %v; want a refusal", result, err)
	}
	if len(h.changes) != 0 {
		t.Errorf("changes = %q; want none", h.changes)
	}
	if names := tempNames(t, base); strings.Join(names, ",") != "PBS_ALL,git,git-old" {
		t.Errorf("the root of the disk holds %q; the late directory must stay", names)
	}
}

func TestLinuxPrepareReportsDirectoryLeftBehind(t *testing.T) {
	// The directory is made, and then its name leads to another directory:
	// the bound one is no longer at the name, the result is a failure that
	// says the directory is left in place, and nothing is removed.
	h, req, base := hybridStand(t, ModeCreateNew)
	target := filepath.Join(base, "git")
	h.afterOpen = func() {
		if err := os.Rename(target, target+"-moved"); err != nil {
			t.Errorf("rename: %v", err)
		}
		if err := os.Mkdir(target, 0o700); err != nil {
			t.Errorf("mkdir: %v", err)
		}
	}
	result, err := prepareWith(context.Background(), req, h)
	if err != nil || result.Status != StatusFailed || !result.Created {
		t.Fatalf("Prepare = %+v, %v; want a failure after the directory was made", result, err)
	}
	reasons := strings.Join(result.Reasons, "\n")
	if !strings.Contains(reasons, "is no longer the directory that was made") || !strings.Contains(reasons, "is left in place") {
		t.Errorf("reasons %q; want the replacement and the directory left in place", result.Reasons)
	}
	if names := tempNames(t, base); strings.Join(names, ",") != "PBS_ALL,git,git-moved,git-old" {
		t.Errorf("the root of the disk holds %q; want the made directory as git-moved and the other one", names)
	}
}

func TestLinuxPrepareReportsErrorLeftBehind(t *testing.T) {
	// The root of the disk is replaced by a symbolic link while the
	// directory is made: the re-check through the name cannot follow it,
	// the error says that the directory is left in place, and it is.
	h, req, base := hybridStand(t, ModeCreateNew)
	moved := base + "-moved"
	t.Cleanup(func() { _ = os.RemoveAll(moved) })
	h.afterMkdir = func() {
		if err := os.Rename(base, moved); err != nil {
			t.Errorf("rename: %v", err)
		}
		if err := os.Symlink(moved, base); err != nil {
			t.Errorf("symlink: %v", err)
		}
	}
	result, err := prepareWith(context.Background(), req, h)
	if err == nil || !strings.Contains(err.Error(), "cannot re-check /mnt/test after the directory was made") {
		t.Fatalf("Prepare error = %v, result %+v; want the re-check to refuse the symbolic link", err, result)
	}
	var left *LeftBehindError
	if !errors.As(err, &left) || left.Path != "/mnt/test/git" || !result.Created {
		t.Errorf("error = %v, Created = %v; want a LeftBehindError for the made directory", err, result.Created)
	}
	if names := tempNames(t, filepath.Join(moved, "git")); len(names) != 0 {
		t.Errorf("the made directory holds %q; want it empty", names)
	}
	if names := tempNames(t, moved); strings.Join(names, ",") != "PBS_ALL,git,git-old" {
		t.Errorf("the root of the disk holds %q; want PBS_ALL, git-old and the made git", names)
	}
}
