//go:build linux

package target

import (
	"context"
	"errors"
	"io"
	"os"
	"syscall"

	"github.com/drdevilster-wq/backuppanelGO/internal/disks"
)

// linuxPreparer is the Linux operating-system layer of Prepare.
type linuxPreparer struct{}

// hostPreparer is the Linux operating-system layer of Prepare.
func hostPreparer() preparer { return linuxPreparer{} }

func (linuxPreparer) supported() error { return nil }

// read collects the live host state the way Check and ProbeWrite read it.
func (linuxPreparer) read(ctx context.Context) (sources, error) {
	listed, err := disks.List(ctx)
	if err != nil {
		return sources{}, err
	}
	src := liveSources()
	mounts, err := readMounts(src.mountInfoPath)
	if err != nil {
		return sources{}, err
	}
	datastores, err := readDatastores(src.pbsConfigPath)
	if err != nil {
		return sources{}, err
	}
	src.disks, src.mounts, src.datastores = listed, mounts, datastores
	return src, nil
}

// openParent binds the root of the disk. Every component of its name is
// opened from the root downwards without following a symbolic link, and the
// descriptor of the last one is kept: what is bound is the directory that
// the name led to when it was opened, whatever the name is changed to later.
func (linuxPreparer) openParent(mountPoint string) (prepareDirectory, error) {
	fd, err := openChain(mountPoint)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: mountPoint, Err: err}
	}
	return &linuxDirectory{fd: fd, path: mountPoint}, nil
}

func (linuxPreparer) probe() probeOS { return linuxProbe{} }

// DirectoryMode is the mode of a directory that Prepare makes. The umask of
// the process may narrow it; nothing widens it afterwards, because Prepare
// changes the permissions of nothing.
const DirectoryMode = 0o755

// makeSubdirectory is mkdirat(2) relative to the bound directory: the name
// is looked up in that directory alone, a symbolic link is not followed, and
// a name that is taken is EEXIST. The error is returned as it is; nothing
// is retried, so the answer never depends on what somebody made meanwhile.
func (d *linuxDirectory) makeSubdirectory(name string) error {
	return syscall.Mkdirat(d.fd, name, DirectoryMode)
}

// openSubdirectory opens the directory named name inside the bound one
// without following a symbolic link: the descriptor is relative to the
// parent's, so the directory that is bound is the one the parent holds,
// whatever the names are changed to later.
func (d *linuxDirectory) openSubdirectory(name string) (prepareDirectory, error) {
	fd, err := openat(d.fd, name, directoryFlags, 0)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: d.path + "/" + name, Err: err}
	}
	return &linuxDirectory{fd: fd, path: d.path + "/" + name}, nil
}

// entries lists every name in the bound directory through its descriptor,
// hidden ones included, without "." and "..". The listing starts at the
// first entry every time: a descriptor keeps the position of the listing
// that read it last.
func (d *linuxDirectory) entries() ([]string, error) {
	if _, err := syscall.Seek(d.fd, 0, io.SeekStart); err != nil {
		return nil, err
	}
	var names []string
	buf := make([]byte, 8192)
	for {
		n, err := readDirent(d.fd, buf)
		if err != nil {
			return nil, err
		}
		if n == 0 {
			return names, nil
		}
		_, _, names = syscall.ParseDirent(buf[:n], -1, names)
	}
}

// readDirent is getdents(2) with a retry on EINTR.
func readDirent(fd int, buf []byte) (int, error) {
	for {
		n, err := syscall.ReadDirent(fd, buf)
		if errors.Is(err, syscall.EINTR) {
			continue
		}
		return n, err
	}
}

var (
	_ preparer         = linuxPreparer{}
	_ prepareDirectory = (*linuxDirectory)(nil)
)
