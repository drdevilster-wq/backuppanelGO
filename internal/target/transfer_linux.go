package target

import (
	"context"
	"errors"
	"os"
	"strings"
)

// BindTransfer pins the checked destination across rsync invocations.
// Verify the pathname still identifies the same directory after Check.
func BindTransfer(ctx context.Context, req Request) (*os.File, error) {
	disk, _, ok := splitTarget(req.Path)
	if !ok {
		return nil, errors.New("invalid destination path")
	}
	mounts, err := readMounts(MountInfoPath)
	if err != nil {
		return nil, err
	}
	mounted := false
	for _, m := range mounts {
		if m.Point == "/mnt/"+disk {
			mounted = true
			break
		}
	}
	if !mounted {
		return nil, ErrUnmounted
	}
	fd, err := openChain(req.Path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, ErrFolderMissing
	}
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(fd), req.Path)
	if err = VerifyTransfer(ctx, req, f); err != nil {
		f.Close()
		if errors.Is(err, ErrPBSConflict) {
			return nil, ErrPBSPreflight
		}
		if uuid, e := MountedUUID(ctx, req.Path); e == nil && !strings.EqualFold(uuid, req.UUID) {
			return nil, ErrUUIDChanged
		}
		return nil, err
	}
	return f, nil
}

func VerifyTransfer(ctx context.Context, req Request, f *os.File) error {
	report, err := Check(ctx, req)
	if err != nil {
		return err
	}
	if report.pbsConflict {
		return ErrPBSConflict
	}
	if !report.Safe {
		return errors.New("unsafe destination")
	}
	current, err := openChain(req.Path)
	if err != nil {
		return err
	}
	other := os.NewFile(uintptr(current), req.Path)
	defer other.Close()
	a, err := f.Stat()
	if err != nil {
		return err
	}
	b, err := other.Stat()
	if err != nil {
		return err
	}
	if !os.SameFile(a, b) {
		return errors.New("destination changed")
	}
	return nil
}
