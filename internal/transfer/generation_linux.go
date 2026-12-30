package transfer

import (
	"bytes"
	"context"
	"encoding/json"

	"fmt"
	"io"
	"os"
	"regexp"
	"strconv"
	"strings"
	"syscall"

	"github.com/drdevilster-wq/backuppanelGO/internal/config"
	"github.com/drdevilster-wq/backuppanelGO/internal/target"
)

const markerName = ".backup-panel.json"

var generationName = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}_[0-9]{4}(_(0[1-9]|[1-9][0-9]+))?$`)

// Oldest first, in publication order. A non-idle phase needs recovery,
// never an automatic restart or another deletion.
type marker struct {
	Version     int      `json:"version"`
	Job         uint64   `json:"job_id"`
	UUID        string   `json:"uuid"`
	Generations []string `json:"generations"`
	Phase       string   `json:"phase"`
	Attempt     string   `json:"attempt,omitempty"`
	Pending     string   `json:"pending,omitempty"`
}

type generationRoot struct {
	root     *os.File
	path     string
	verify   func() error
	state    marker
	previous []byte
	dirs     map[string]os.FileInfo
}

func readMarker(path string) ([]byte, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > 16384 || info.Sys().(*syscall.Stat_t).Nlink != 1 {
		return nil, ErrLayout
	}
	return io.ReadAll(io.LimitReader(f, 16385))
}

func inspectRoot(root *os.File, r Request, hasSuccess bool, verify func() error) (*generationRoot, error) {
	g := &generationRoot{root: root, path: fmt.Sprintf("/proc/self/fd/%d/", root.Fd()), verify: verify, dirs: map[string]os.FileInfo{}}
	entries, err := os.ReadDir(g.path)
	if err != nil {
		return nil, err
	}
	if len(entries) == 0 && !hasSuccess {
		g.state = marker{Version: 1, Job: r.ID, UUID: r.Destination.UUID, Generations: []string{}, Phase: "idle"}
		return g, nil
	}
	raw, err := readMarker(g.path + markerName)
	if err != nil || json.Unmarshal(raw, &g.state) != nil {
		return nil, ErrLayout
	}
	m := g.state
	canonical, _ := json.Marshal(m)
	if !bytes.Equal(raw, canonical) || m.Version != 1 || m.Job != r.ID || m.UUID != r.Destination.UUID || m.Phase != "idle" || m.Pending != "" || m.Attempt != "" || m.Generations == nil || len(m.Generations) > 2 || len(entries) != len(m.Generations)+1 || hasSuccess && len(m.Generations) == 0 {
		return nil, ErrLayout
	}
	for _, name := range m.Generations {
		if !generationName.MatchString(name) || g.dirs[name] != nil {
			return nil, ErrLayout
		}
		info, err := os.Lstat(g.path + name)
		if err != nil || !info.IsDir() {
			return nil, ErrLayout
		}
		g.dirs[name] = info
	}
	g.previous = raw
	return g, nil
}

func (g *generationRoot) check() error {
	if err := g.verify(); err != nil {
		return err
	}
	raw, err := readMarker(g.path + markerName)
	if g.previous == nil {
		if !os.IsNotExist(err) {
			return ErrLayout
		}
	} else if err != nil || !bytes.Equal(raw, g.previous) {
		return ErrLayout
	}
	entries, err := os.ReadDir(g.path)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if e.Name() != markerName && g.dirs[e.Name()] == nil {
			return ErrLayout
		}
	}
	for name, old := range g.dirs {
		cur, err := os.Lstat(g.path + name)
		if err != nil || !os.SameFile(old, cur) {
			return ErrLayout
		}
	}
	return nil
}

func (g *generationRoot) save() error {
	if err := g.check(); err != nil {
		return err
	}
	raw, err := json.Marshal(g.state)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(g.path, ".marker-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(raw)
	if err == nil {
		err = tmp.Sync()
	}
	if e := tmp.Close(); err == nil {
		err = e
	}
	if err != nil {
		return err
	}
	if err = os.Rename(tmp.Name(), g.path+markerName); err != nil {
		return err
	}
	g.previous = raw
	return g.root.Sync()
}

func (g *generationRoot) oldest() string {
	if len(g.state.Generations) == 2 {
		return g.state.Generations[0]
	}
	return ""
}

func Oldest(ctx context.Context, r Request, hasSuccess bool) (string, error) {
	root, err := target.BindTransfer(ctx, r.Destination)
	if err != nil {
		return "", err
	}
	defer root.Close()
	g, err := inspectRoot(root, r, hasSuccess, func() error { return target.VerifyTransfer(ctx, r.Destination, root) })
	if err != nil {
		return "", err
	}
	return g.oldest(), nil
}

type sourceSession func(func(endpoint) error) error

func generate(ctx context.Context, r Request, opt GenerationOptions) (Result, error) {
	root, err := target.BindTransfer(ctx, r.Destination)
	if err != nil {
		return Result{}, err
	}
	defer root.Close()
	g, err := inspectRoot(root, r, opt.HasSuccess, func() error { return target.VerifyTransfer(ctx, r.Destination, root) })
	if err != nil {
		return Result{}, err
	}
	return g.publish(ctx, opt, func(run func(endpoint) error) error { return withSource(ctx, r, run) })
}

func (g *generationRoot) publish(ctx context.Context, opt GenerationOptions, session sourceSession) (result Result, err error) {
	oldest := g.oldest()
	if opt.ExpectedOldest != nil && *opt.ExpectedOldest != oldest {
		return result, ErrRotationChanged
	}
	name, err := g.nextName(opt)
	if err != nil {
		return result, err
	}
	return g.writeGeneration(ctx, opt, session, name, false)
}

func (g *generationRoot) nextName(opt GenerationOptions) (string, error) {
	m := &g.state
	base := opt.At.UTC().Format("2006-01-02_1504")
	name := base
	next := 0
	for _, prev := range m.Generations {
		if prev == base {
			next = max(next, 1)
		} else if suffix, ok := strings.CutPrefix(prev, base+"_"); ok {
			n, err := strconv.ParseUint(suffix, 10, 31)
			if err != nil {
				return "", ErrLayout
			}
			next = max(next, int(n)+1)
		}
	}
	if next > 0 {
		name = fmt.Sprintf("%s_%02d", base, next)
	}
	return name, nil
}
func (g *generationRoot) writeGeneration(ctx context.Context, opt GenerationOptions, session sourceSession, name string, resume bool) (result Result, err error) {
	oldest := g.oldest()
	m := &g.state
	staging := name + ".incomplete"
	phase := func(p config.Phase) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := opt.Record(p, name); err != nil {
			return err
		}
		m.Phase, m.Pending, m.Attempt = string(p), name, opt.Attempt
		return g.save()
	}
	idle := func() error {
		m.Phase, m.Pending, m.Attempt = "idle", "", ""
		return g.save()
	}
	if err = phase(config.Copying); err != nil {
		return result, err
	}
	if g.dirs[staging] == nil {
		if err = os.Mkdir(g.path+staging, 0700); err != nil {
			return result, err
		}
	} else if !resume {
		return result, ErrLayout
	}
	fd, err := syscall.Openat(int(g.root.Fd()), staging, syscall.O_DIRECTORY|syscall.O_NOFOLLOW|syscall.O_RDONLY|syscall.O_CLOEXEC, 0)
	if err != nil {
		return result, err
	}
	dst := os.NewFile(uintptr(fd), staging)
	defer dst.Close()
	info, err := dst.Stat()
	if err != nil {
		return result, err
	}
	if old := g.dirs[staging]; old != nil && !os.SameFile(old, info) {
		return result, ErrLayout
	}
	g.dirs[staging] = info
	if err = g.check(); err != nil {
		return result, err
	}
	err = session(func(src endpoint) error {
		if n := len(m.Generations); n > 0 {
			src.basis = m.Generations[n-1]
		}
		var e error
		src.resume = resume
		result, e = synchronize(ctx, src, dst, resume, g.check)
		return e
	})
	// Includes SMB cleanup. A failed transfer never reaches rename.
	if err != nil {
		return result, err
	}
	if result.Empty {
		if resume {
			return result, ErrEmptyResume
		}
		if err = g.check(); err != nil {
			return result, err
		}
		if err = syscall.Rmdir(g.path + staging); err != nil {
			return result, err
		}
		delete(g.dirs, staging)
		return result, idle()
	}
	if err = dst.Sync(); err != nil {
		return result, err
	}
	if err = phase(config.Publishing); err != nil {
		return result, err
	}
	if err = os.Rename(g.path+staging, g.path+name); err != nil {
		return result, err
	}
	delete(g.dirs, staging)
	g.dirs[name] = info
	if err = g.root.Sync(); err != nil {
		return result, err
	}
	m.Generations = append(m.Generations, name)
	result.Generation = name
	if oldest != "" {
		// Both the job and disk must record rotation before touching the old tree.
		if err = phase(config.Rotating); err != nil {
			return result, err
		}
		if resume {
			return result, ErrAwaitRotation
		}
		if err = g.check(); err != nil {
			return result, err
		}
		if err = ctx.Err(); err != nil {
			return result, err
		}
		if err = os.RemoveAll(g.path + oldest); err != nil {
			return result, err
		}
		delete(g.dirs, oldest)
		m.Generations = m.Generations[1:]
		result.Retired = oldest
	}
	return result, idle()
}
