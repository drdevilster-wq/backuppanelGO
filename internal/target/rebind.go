package target

import (
	"context"
	"errors"
	"github.com/drdevilster-wq/backuppanelGO/internal/disks"
)

var ErrUUIDChanged = errors.New("destination filesystem UUID changed before transfer")
var ErrFolderMissing = errors.New("destination directory missing before transfer")

// MountedUUID discovers a candidate only. BindTransfer must verify the live path.
func MountedUUID(ctx context.Context, path string) (string, error) {
	disk, _, ok := splitTarget(path)
	if !ok {
		return "", ErrUnmounted
	}
	list, err := disks.List(ctx)
	if err != nil {
		return "", err
	}
	var uuid string
	for _, d := range list.Disks {
		if d.MountPoint != nil && *d.MountPoint == "/mnt/"+disk {
			if uuid != "" || d.UUID == "" {
				return "", ErrUnmounted
			}
			uuid = d.UUID
		}
	}
	if uuid == "" {
		return "", ErrUnmounted
	}
	return uuid, nil
}
