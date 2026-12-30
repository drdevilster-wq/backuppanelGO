//go:build !linux

package smbsource

import "context"

// readShareDirectory is the read of one directory of the mounted share on
// every system but Linux. It never runs: the mount is refused before it
// could, for the walk depends on descriptors opened without following a
// symbolic link and cannot be made safe elsewhere.
func readShareDirectory(ctx context.Context, root, subdir string) (empty bool, err error) {
	return false, ErrUnsupported
}

func previewShare(context.Context, string, string) ([]Entry, error) { return nil, ErrUnsupported }
