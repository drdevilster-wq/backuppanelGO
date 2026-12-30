package transfer

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"reflect"
	"syscall"
	"time"

	"github.com/drdevilster-wq/backuppanelGO/internal/target"
)

// A nil confirmation is read-only. Re-open and recheck everything on submission.
func InspectBinding(ctx context.Context, b Binding, confirmed *DiskPreview) (DiskPreview, error) {
	root, err := target.BindTransfer(ctx, b.Destination)
	if err != nil {
		return DiskPreview{}, err
	}
	defer root.Close()
	return inspectBinding(root, b, confirmed, func() error { return target.VerifyTransfer(ctx, b.Destination, root) })
}

func inspectBinding(root *os.File, b Binding, confirmed *DiskPreview, verify func() error) (DiskPreview, error) {
	var p DiskPreview
	var g *generationRoot
	h := sha256.New()
	fingerprint := func(info os.FileInfo) {
		st := info.Sys().(*syscall.Stat_t)
		fmt.Fprintf(h, "%q:%d:%d:%v;", info.Name(), st.Dev, st.Ino, st.Ctim)
	}
	info, err := root.Stat()
	if err != nil {
		return p, err
	}
	fingerprint(info)
	if b.Scheduled {
		req := Request{ID: b.ID, Destination: b.Destination}
		req.Destination.UUID = b.OldUUID
		g, err = inspectRoot(root, req, b.HasSuccess, verify)
		// A previous confirmation may have persisted the marker before config.json.
		if err != nil && b.OldUUID != b.Destination.UUID {
			req.Destination.UUID = b.Destination.UUID
			g, err = inspectRoot(root, req, b.HasSuccess, verify)
		}
		if err != nil {
			return p, err
		}
		if err = g.check(); err != nil {
			return p, err
		}
		h.Write(g.previous)
		p.Generations = g.state.Generations
		for _, name := range p.Generations {
			if _, err = time.Parse("2006-01-02_1504", name[:15]); err != nil {
				return p, ErrLayout
			}
			fingerprint(g.dirs[name])
		}
	}
	p.Stamp = fmt.Sprintf("%x", h.Sum(nil))
	if confirmed == nil {
		return p, nil
	}
	if !reflect.DeepEqual(p, *confirmed) {
		return p, ErrRotationChanged
	}
	if err = verify(); err != nil {
		return p, err
	}
	if g != nil && g.previous != nil && g.state.UUID != b.Destination.UUID {
		g.state.UUID = b.Destination.UUID
		if err = g.save(); err != nil {
			return p, err
		}
	}
	return p, verify()
}
