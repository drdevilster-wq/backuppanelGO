package smbsource

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

func cleanupStale(ctx context.Context, base, table string, log *slog.Logger) error {
	sys := linuxSystem{}
	mounts, err := sys.readMounts(table)
	if err != nil {
		return err
	}
	if len(mounts) == 0 || len(at(mounts, base)) != 0 || len(at(mounts, filepath.Dir(base))) != 0 {
		return errors.New("unsafe SMB workspace mount layout")
	}
	fd, err := openChain(base)
	if errors.Is(err, syscall.ENOENT) {
		return nil
	}
	if err != nil {
		return err
	}
	root := &linuxDir{fd: fd, path: base}
	defer root.close()
	if err := root.protected(); err != nil {
		return err
	}
	if err := syscall.Flock(fd, syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return fmt.Errorf("SMB workspace in use: %w", err)
	}
	names, err := root.entries()
	if err != nil {
		return err
	}
	for _, name := range names {
		if err := ctx.Err(); err != nil {
			return err
		}
		id, ok := strings.CutPrefix(name, operationPrefix)
		if !ok || len(id) != operationRandom*2 || strings.Trim(id, "0123456789abcdef") != "" {
			log.Warn("SMB cleanup skipped unknown entry", "name", name)
			continue
		}
		mounts, err = sys.readMounts(table)
		if err != nil {
			return err
		}
		if len(mounts) == 0 {
			return errors.New("empty mount table")
		}
		if err := cleanOperation(ctx, root, name, table, mounts); err != nil {
			log.Warn("SMB cleanup left operation", "operation", name, "reason", err)
		} else {
			log.Info("SMB cleanup removed operation", "operation", name)
		}
	}
	return ctx.Err()
}

// Refuse mounts on the operation itself, nested mounts, bind aliases and
// anything outside the layout produced by mount.cifs for this package.
func staleMount(mounts []mountEntry, path string) (mountEntry, error) {
	point := filepath.Join(path, mountPointName)
	nested := inside(mounts, path)
	if len(at(mounts, path)) != 0 || len(nested) > 1 {
		return mountEntry{}, errors.New("unexpected or stacked mount")
	}
	if len(nested) == 0 {
		return mountEntry{}, nil
	}
	m := nested[0]
	if m.Point != point {
		return mountEntry{}, errors.New("unexpected nested mount")
	}
	if m.FSType != "cifs" {
		return mountEntry{}, errors.New("unexpected filesystem type")
	}
	host, share, ok := strings.Cut(strings.TrimPrefix(m.Source, "//"), "/")
	ip, err := netip.ParseAddr(host)
	if !ok || !strings.HasPrefix(m.Source, "//") || err != nil || !ip.Is4() || checkShare(share) != nil {
		return mountEntry{}, errors.New("unexpected SMB source")
	}
	if _, why := verifyMounted(mounts, point, m.Source); why != "" {
		return mountEntry{}, errors.New(why)
	}
	for _, other := range mounts {
		if other.Device == m.Device && other.ID != m.ID {
			return mountEntry{}, errors.New("another mount uses this device")
		}
	}
	return m, nil
}

func cleanOperation(ctx context.Context, root *linuxDir, name, table string, mounts []mountEntry) error {
	path := filepath.Join(root.path, name)
	mount, err := staleMount(mounts, path)
	if err != nil {
		return err
	}
	op, err := root.child(name)
	if err != nil {
		return err
	}
	defer op.close()
	if err := op.protected(); err != nil {
		return err
	}
	names, err := op.entries()
	if err != nil {
		return err
	}
	var cred, point bool
	for _, n := range names {
		switch n {
		case credName:
			cred = true
		case mountPointName:
			point = true
		default:
			return errors.New("unexpected operation contents")
		}
	}
	if cred {
		// Inspect metadata without opening for reading, even for a FIFO or link.
		fd, err := openat(op.fd, credName, oPath|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
		if err != nil {
			return err
		}
		var st syscall.Stat_t
		err = syscall.Fstat(fd, &st)
		syscall.Close(fd)
		if err != nil {
			return err
		}
		if st.Mode != syscall.S_IFREG|0600 || int(st.Uid) != os.Geteuid() || st.Nlink != 1 {
			return errors.New("unexpected credentials file")
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if mount.ID != "" {
		if !point {
			return errors.New("mount directory disappeared")
		}
		sys := linuxSystem{}
		current, err := sys.readMounts(table)
		if err != nil {
			return err
		}
		now, err := staleMount(current, path)
		if err != nil || now != mount {
			return errors.New("mount changed before cleanup")
		}
		if err := sys.unmount(mount.Point); err != nil {
			return err
		}
		current, err = sys.readMounts(table)
		if err != nil {
			return err
		}
		if len(current) == 0 || len(at(current, path)) != 0 || len(inside(current, path)) != 0 {
			return errors.New("mount removal not confirmed")
		}
	}
	if point {
		dir, err := op.child(mountPointName)
		if err != nil {
			return err
		}
		err = dir.protected()
		dir.close()
		if err != nil {
			return err
		}
		// rmdir refuses nonempty directories and active mounts.
		if err := op.removeDirectory(mountPointName); err != nil {
			return err
		}
	}
	if cred {
		if err := op.remove(credName); err != nil {
			return err
		}
	}
	return root.removeDirectory(name)
}
