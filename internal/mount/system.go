package mount

import (
	"context"

	"github.com/drdevilster-wq/backuppanelGO/internal/disks"
	"github.com/drdevilster-wq/backuppanelGO/internal/target"
)

// system is the operating-system layer. Every method is one read of the
// host or one system call; the rules live in mountWith and unmountWith.
type system interface {
	// supported reports why the operations cannot run here, or nil.
	supported() error
	// listDisks is disks.List: fresh and read-only.
	listDisks(ctx context.Context) (disks.Result, error)
	// readState reads the mount table and the PBS datastore configuration.
	readState(mountInfo, pbsConfig string) (target.State, error)
	// inspect tells what a path is: "" when it does not exist, "dir",
	// "link", "mount" for a mount point, "other" for anything else.
	inspect(path string) (string, error)
	// device is the "major:minor" of the block device node.
	device(partition string) (string, error)
	// makeDirectory creates exactly one directory named name under mnt,
	// relative to the descriptor of mnt. It fails when the name exists.
	makeDirectory(mnt, name string) error
	// bind opens a directory without following a symbolic link and keeps
	// its descriptor: every further step goes through it.
	bind(path string) (bound, error)
	// mount mounts the partition on the bound directory with the given
	// per-mount options.
	mount(partition string, target bound, options string) error
	// unmount unmounts the directory by its validated absolute name: no
	// force, no lazy detaching, and the last component of the path is not
	// followed. The caller has closed its own descriptor before.
	unmount(name string) error
}

// bound is a directory held by a descriptor.
type bound interface {
	// name is the absolute path the directory was opened by, validated
	// component by component without following a symbolic link. It is the
	// only name umount(2) may be given: /proc/self/fd/N is a symbolic link,
	// and an open descriptor would keep the filesystem busy.
	name() string
	// entries lists the names in the directory.
	entries() ([]string, error)
	// device is the "major:minor" of the filesystem the directory is seen
	// on: the device of the directory itself, not of a followed link.
	device() (string, error)
	// path is the name the kernel can mount on: /proc/self/fd/N of the
	// descriptor, so that the mount lands on what was opened.
	path() string
	close() error
}
