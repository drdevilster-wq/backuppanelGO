package transfer

import (
	"context"
	"fmt"
	"io"
	"os"
	"syscall"

	"github.com/drdevilster-wq/backuppanelGO/internal/target"
)

func compareSource(ctx context.Context, r Request, scheduled, hasSuccess bool) (Comparison, error) {
	root, err := target.BindTransfer(ctx, r.Destination)
	if err != nil {
		return Comparison{}, err
	}
	defer root.Close()
	return compareRoot(ctx, root, r, scheduled, hasSuccess, func() error { return target.VerifyTransfer(ctx, r.Destination, root) }, func(run func(endpoint) error) error { return withSource(ctx, r, run) })
}

func compareRoot(ctx context.Context, root *os.File, r Request, scheduled, hasSuccess bool, verify func() error, session sourceSession) (Comparison, error) {
	var report Comparison
	dst := root
	if scheduled {
		g, err := inspectRoot(root, r, hasSuccess, verify)
		if err != nil {
			return Comparison{}, err
		}
		names := g.state.Generations
		if len(names) == 0 {
			return Comparison{}, ErrNoGeneration
		}
		report.Generation = names[len(names)-1]
		dst, err = openCompareDir(root, report.Generation)
		if err != nil {
			return Comparison{}, err
		}
		defer dst.Close()
		info, err := dst.Stat()
		if err != nil || !os.SameFile(info, g.dirs[report.Generation]) {
			return Comparison{}, ErrLayout
		}
		verify = g.check
	}
	if err := verify(); err != nil {
		return Comparison{}, err
	}
	err := session(func(src endpoint) error {
		m := newManifest()
		m.compare = true
		s, err := runRsync(ctx, src, dst, true, m)
		if err != nil {
			return err
		}
		if err = m.validate(s); err != nil {
			return err
		}
		if err = verify(); err != nil {
			return err
		}
		// Only walk names from the local filesystem. Never open a sender-supplied path.
		if err = report.scan(ctx, dst, ".", "", m.keep); err != nil {
			return err
		}
		for name, kind := range m.keep {
			if err = ctx.Err(); err != nil {
				return err
			}
			switch kind {
			case '+':
				report.SourceOnly.add(name)
			case 'd':
			default:
				return errManifest // a previously seen destination disappeared
			}
		}
		return nil
	})
	if err != nil {
		return Comparison{}, err
	}
	if err = verify(); err != nil {
		return Comparison{}, err
	}
	if err = ctx.Err(); err != nil {
		return Comparison{}, err
	}
	return report, nil
}

func openCompareDir(parent *os.File, name string) (*os.File, error) {
	fd, err := syscall.Openat(int(parent.Fd()), name, syscall.O_DIRECTORY|syscall.O_NOFOLLOW|syscall.O_RDONLY|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(fd), fmt.Sprintf("/proc/self/fd/%d", fd))
	var a, b syscall.Stat_t
	if err = syscall.Fstat(int(parent.Fd()), &a); err == nil {
		err = syscall.Fstat(fd, &b)
	}
	if err != nil || a.Dev != b.Dev {
		f.Close()
		if err != nil {
			return nil, err
		}
		return nil, ErrLayout
	}
	return f, nil
}

func (c *Comparison) scan(ctx context.Context, parent *os.File, component, prefix string, files map[string]byte) error {
	dir, err := openCompareDir(parent, component)
	if err != nil {
		return err
	}
	defer dir.Close()
	for {
		entries, err := dir.ReadDir(256)
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		for _, entry := range entries {
			if err = ctx.Err(); err != nil {
				return err
			}
			name := prefix + entry.Name()
			if entry.IsDir() {
				e := c.scan(ctx, dir, entry.Name(), name+"/", files)
				if e != nil {
					return e
				}
				continue
			}
			if !entry.Type().IsRegular() {
				continue
			}
			switch files[name] {
			case 'f':
				c.Equal.add(name)
			case 'c':
				c.Changed.add(name)
			case 0, 'd':
				c.BackupOnly.add(name)
			default:
				return errManifest
			}
			delete(files, name)
		}
	}
}
