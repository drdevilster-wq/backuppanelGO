package transfer

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"syscall"

	"github.com/drdevilster-wq/backuppanelGO/internal/config"
	"github.com/drdevilster-wq/backuppanelGO/internal/source"
	"github.com/drdevilster-wq/backuppanelGO/internal/target"
)

// Never update metadata on an inode shared with a published generation.
// Drop only its staging name. --link-dest may reuse it if still identical.
func detachShared(ctx context.Context, dir *os.File) error {
	fd, err := syscall.Openat(int(dir.Fd()), ".", syscall.O_DIRECTORY|syscall.O_RDONLY|syscall.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	return detachDir(ctx, fd)
}

func detachDir(ctx context.Context, fd int) error {
	dir := os.NewFile(uintptr(fd), fmt.Sprintf("/proc/self/fd/%d", fd))
	defer dir.Close()
	entries, err := dir.ReadDir(-1)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if err := ctx.Err(); err != nil {
			return err
		}
		if e.IsDir() {
			child, err := syscall.Openat(fd, e.Name(), syscall.O_DIRECTORY|syscall.O_NOFOLLOW|syscall.O_RDONLY|syscall.O_CLOEXEC, 0)
			if err != nil {
				return err
			}
			if err = detachDir(ctx, child); err != nil {
				return err
			}
			continue
		}
		info, err := e.Info()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return ErrLayout
		}
		if info.Sys().(*syscall.Stat_t).Nlink > 1 {
			if err = syscall.Unlinkat(fd, e.Name()); err != nil {
				return err
			}
		}
	}
	return nil
}

func InspectRecovery(ctx context.Context, r RecoveryRequest) (RecoveryPlan, error) {
	root, err := target.BindTransfer(ctx, r.Destination)
	if err != nil {
		return RecoveryPlan{}, err
	}
	defer root.Close()
	_, p, err := reconcile(root, r, func() error { return target.VerifyTransfer(ctx, r.Destination, root) })
	return p, err
}

// Compare the persisted attempt, disk marker and exact set of directories.
// Merely inspecting a recovery never repairs or removes anything.
func reconcile(root *os.File, r RecoveryRequest, verify func() error) (*generationRoot, RecoveryPlan, error) {
	bad := func() (*generationRoot, RecoveryPlan, error) { return nil, RecoveryPlan{}, ErrLayout }
	a := r.Run
	p := RecoveryPlan{Attempt: a.ID, Target: a.Target, Kind: "unfinished"}
	if a.ID == "" {
		return bad()
	}
	path := fmt.Sprintf("/proc/self/fd/%d/", root.Fd())
	raw, err := readMarker(path + markerName)
	var m marker
	if err == nil {
		if json.Unmarshal(raw, &m) != nil {
			return bad()
		}
		canonical, _ := json.Marshal(m)
		if !bytes.Equal(raw, canonical) || m.Version != 1 || m.Job != r.ID || m.UUID != r.Destination.UUID || m.Generations == nil {
			return bad()
		}
	} else if !os.IsNotExist(err) {
		return bad()
	}
	var g *generationRoot
	if m.Phase == "idle" || err != nil {
		g, err = inspectRoot(root, r.Request, r.HasSuccess, verify)
		if err != nil {
			return bad()
		}
		names := g.state.Generations
		if len(names) > 0 && names[len(names)-1] == a.Target {
			if a.Phase != config.Publishing && a.Phase != config.Rotating {
				return bad()
			}
			p.Kind = "finalize"
		} else if a.Phase != config.Checking && a.Phase != config.Copying {
			return bad()
		}
	} else {
		if m.Attempt != a.ID || m.Pending != a.Target || !generationName.MatchString(a.Target) {
			return bad()
		}
		g = &generationRoot{root: root, path: path, verify: verify, state: m, previous: raw, dirs: map[string]os.FileInfo{}}
		entries, err := os.ReadDir(path)
		if err != nil {
			return bad()
		}
		for _, e := range entries {
			if e.Name() == markerName {
				continue
			}
			if !e.IsDir() {
				return bad()
			}
			info, err := e.Info()
			if err != nil {
				return bad()
			}
			g.dirs[e.Name()] = info
		}
		names := m.Generations
		allowed := map[string]bool{}
		for _, name := range names {
			if !generationName.MatchString(name) || allowed[name] {
				return bad()
			}
			allowed[name] = true
		}
		staged := a.Target + ".incomplete"
		switch m.Phase {
		case "rotating":
			if a.Phase != config.Rotating || len(names) != 3 || names[2] != a.Target {
				return bad()
			}
		case "copying", "publishing", "discarding":
			if len(names) > 2 || allowed[a.Target] || r.HasSuccess && len(names) == 0 {
				return bad()
			}
			if m.Phase == "copying" && a.Phase != config.Copying && a.Phase != config.Publishing {
				return bad()
			}
			if m.Phase == "publishing" && a.Phase != config.Publishing && a.Phase != config.Rotating && !(a.Phase == config.Copying && g.dirs[staged] != nil) {
				return bad()
			}
			if g.dirs[a.Target] != nil {
				if m.Phase != "publishing" || g.dirs[staged] != nil {
					return bad()
				}
				allowed[a.Target] = true
				names = append(names, a.Target)
				g.state.Generations = names
			} else {
				if a.Phase == config.Rotating || m.Phase == "publishing" && g.dirs[staged] == nil {
					return bad()
				}
				if m.Phase == "discarding" {
					p.Kind = "discard"
				}
				if g.dirs[staged] != nil {
					allowed[staged] = true
				}
			}
		default:
			return bad()
		}
		if len(names) == 3 {
			if g.dirs[names[0]] == nil {
				if m.Phase != "rotating" {
					return bad()
				}
				delete(allowed, names[0])
				g.state.Generations = names[1:]
				p.Kind = "finalize"
			} else {
				p.Kind = "rotate"
				p.Oldest = names[0]
			}
		} else if g.dirs[a.Target] != nil {
			p.Kind = "finalize"
		}
		if len(allowed) != len(g.dirs) {
			return bad()
		}
		for name := range allowed {
			if g.dirs[name] == nil {
				return bad()
			}
		}
	}
	if err = g.check(); err != nil {
		return nil, RecoveryPlan{}, err
	}
	h := sha256.New()
	h.Write(g.previous)
	entries, err := os.ReadDir(path)
	if err != nil {
		return bad()
	}
	for _, e := range entries {
		info, err := e.Info()
		if err != nil {
			return bad()
		}
		st := info.Sys().(*syscall.Stat_t)
		fmt.Fprintf(h, "%q:%d:%d:%v;", e.Name(), st.Dev, st.Ino, st.Ctim)
	}
	p.Stamp = fmt.Sprintf("%x", h.Sum(nil))
	return g, p, nil
}

func (e *Engine) Recover(ctx context.Context, r RecoveryRequest, confirmed RecoveryPlan, action string, opt GenerationOptions) (Result, error) {
	if _, busy := e.active.LoadOrStore(r.ID, true); busy {
		return Result{}, ErrBusy
	}
	defer e.active.Delete(r.ID)
	root, err := target.BindTransfer(ctx, r.Destination)
	if err != nil {
		return Result{}, err
	}
	defer root.Close()
	g, p, err := reconcile(root, r, func() error { return target.VerifyTransfer(ctx, r.Destination, root) })
	if err != nil {
		return Result{}, err
	}
	if confirmed != p || opt.Attempt != p.Attempt {
		return Result{}, ErrRotationChanged
	}
	session := func(run func(endpoint) error) error {
		provider, err := source.New(r.Source)
		if err != nil {
			return err
		}
		if err = provider.Validate(); err != nil {
			return err
		}
		return withSource(ctx, r.Request, run)
	}
	return g.resolve(ctx, p, action, opt, session)
}

func (g *generationRoot) resolve(ctx context.Context, p RecoveryPlan, action string, opt GenerationOptions, session sourceSession) (Result, error) {
	var result Result
	if err := ctx.Err(); err != nil {
		return result, err
	}
	if err := g.check(); err != nil {
		return result, err
	}
	m := &g.state
	switch {
	case p.Kind == "unfinished" && action == "resume":
		name := p.Target
		if name == "" {
			var err error
			name, err = g.nextName(opt)
			if err != nil {
				return result, err
			}
		}
		if !generationName.MatchString(name) || !strings.HasPrefix(name, opt.At.UTC().Format("2006-01-02_1504")) || g.dirs[name] != nil {
			return result, ErrLayout
		}
		return g.writeGeneration(ctx, opt, session, name, true)
	case (p.Kind == "unfinished" || p.Kind == "discard") && action == "skip":
		staging := p.Target + ".incomplete"
		if g.dirs[staging] != nil {
			m.Phase = "discarding"
			if err := g.save(); err != nil {
				return result, err
			}
			if err := g.check(); err != nil {
				return result, err
			}
			if err := os.RemoveAll(g.path + staging); err != nil {
				return result, err
			}
			delete(g.dirs, staging)
		}
	case p.Kind == "rotate" && action == "rotate":
		if len(m.Generations) != 3 || p.Oldest != m.Generations[0] || m.Generations[2] != p.Target {
			return result, ErrLayout
		}
		if err := opt.Record(config.Rotating, p.Target); err != nil {
			return result, err
		}
		m.Phase = "rotating"
		if err := g.save(); err != nil {
			return result, err
		}
		if err := g.check(); err != nil {
			return result, err
		}
		if err := os.RemoveAll(g.path + p.Oldest); err != nil {
			return result, err
		}
		delete(g.dirs, p.Oldest)
		m.Generations = m.Generations[1:]
		result.Generation = p.Target
		result.Retired = p.Oldest
	case p.Kind == "finalize" && action == "finalize":
		result.Generation = p.Target
		if m.Phase == "idle" {
			return result, nil
		}
	default:
		return result, ErrLayout
	}
	m.Phase, m.Pending, m.Attempt = "idle", "", ""
	return result, g.save()
}
