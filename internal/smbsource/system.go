package smbsource

import (
	"context"
	"errors"
	"io/fs"
)

// ErrUnsupported is returned where a mount cannot be made: it depends on
// mount.cifs, umount(2) and descriptors opened without following links.
var ErrUnsupported = errors.New("smbsource: mounting an SMB share is available on Linux only")

// errMountBusy is the unmount of a mount that a process still uses.
var errMountBusy = errors.New("the mount is busy")

// system is the operating-system layer: the protected base directory, the
// mount table, mount.cifs and umount(2). The rules live in openWith and
// cleanup.
type system interface {
	// supported reports why a mount cannot be made here, or nil.
	supported() error
	// helper is the path of the utility of the host, looked up once.
	helper(name string) (string, error)
	// openBase opens the base directory without following a symbolic link,
	// making the directories of its path that are missing, and keeps its
	// descriptor. The directory must belong to the effective user and have
	// mode 0700: it holds the credentials files.
	openBase(path string) (bound, error)
	// readMounts reads the mount table.
	readMounts(file string) ([]mountEntry, error)
	// unmount unmounts the directory by its validated absolute name: no
	// force, no detaching, and the last component of the path is not
	// followed. errMountBusy is wrapped when a process still uses it.
	unmount(name string) error
	// run starts mount.cifs with the given arguments and environment, with
	// the null device as its standard input, waits until it is gone and
	// returns how it ended. When the context ends first the utility is
	// killed, and the error of the context is returned once it is gone.
	run(ctx context.Context, path string, args, env []string) (utilityOutput, error)
}

// bound is a directory held by a descriptor, so that every further step
// goes through what was opened and a symbolic link is never followed.
type bound interface {
	// name is the absolute path the directory was opened by.
	name() string
	// identity is the device and the inode of the directory: what tells it
	// from anything that may appear at its name later.
	identity() (string, error)
	// device is the "major:minor" of the filesystem the directory is seen
	// on: that of the mount once something is mounted on it.
	device() (string, error)
	// entries lists the names in the directory.
	entries() ([]string, error)
	// directory opens a child directory without following a link.
	directory(name string) (bound, error)
	// makeDirectory creates exactly one directory with exactly the given
	// permission bits, and fails when the name exists (fs.ErrExist).
	makeDirectory(name string, mode fs.FileMode) (bound, error)
	// writeFile creates exactly one file with exactly the given permission
	// bits and nothing but data in it, and fails when the name exists.
	writeFile(name string, data []byte, mode fs.FileMode) error
	// remove unlinks a file of the directory by name.
	remove(name string) error
	// removeDirectory removes an empty directory of the directory by name.
	removeDirectory(name string) error
	close() error
}

// utilityOutput is how mount.cifs ended: its exit status, negative when a
// signal ended it, and what it wrote.
type utilityOutput struct {
	Status int
	Stdout string
	Stderr string
}
