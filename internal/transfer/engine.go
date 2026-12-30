// Package transfer copies files and optionally reconciles a confirmed manual mirror.
package transfer

import (
	"context"
	"errors"
	"fmt"
	"github.com/drdevilster-wq/backuppanelGO/internal/config"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/drdevilster-wq/backuppanelGO/internal/source"
	"github.com/drdevilster-wq/backuppanelGO/internal/target"
)

type Request struct {
	ID          uint64
	Source      source.Config
	Destination target.Request
}

type GenerationOptions struct {
	At         time.Time
	Attempt    string
	HasSuccess bool
	// A non-nil pointer binds Play to the exact oldest name shown in its warning.
	ExpectedOldest *string
	Record         func(config.Phase, string) error
}

type Result struct {
	Generation       string
	Retired          string
	Removed          uint64
	Empty            bool
	PlannedBytes     uint64
	TransferredBytes uint64
}

type Failure struct {
	Phase string
	Code  int
}

func (f *Failure) Error() string {
	reason := map[int]string{23: "partial transfer", 24: "source files vanished", 30: "I/O timeout", 255: "SSH connection failed"}[f.Code]
	if reason == "" {
		reason = "transfer failed"
	}
	return fmt.Sprintf("rsync %s: %s (exit %d)", f.Phase, reason, f.Code)
}

var ErrLayout = errors.New("generation layout requires manual review")
var ErrRotationChanged = errors.New("rotation confirmation is out of date")
var ErrBusy = errors.New("transfer already running")
var ErrSMBSource = errors.New("cannot open SMB source")
var ErrSpace = errors.New("insufficient free space")
var ErrStats = errors.New("invalid or incomplete rsync statistics")

// Use one Engine per service. Cancellation does not free the job ID until
// the process has stopped and the SMB session has closed.
type Engine struct{ active sync.Map }

func (e *Engine) Copy(ctx context.Context, r Request) (Result, error) {
	return e.run(ctx, r, false, nil)
}

// Mirror is destructive. Call only for a confirmed manual job.
func (e *Engine) Mirror(ctx context.Context, r Request, confirmed bool) (Result, error) {
	if !confirmed {
		return Result{}, errors.New("mirror confirmation required")
	}
	return e.run(ctx, r, true, nil)
}

func (e *Engine) Generation(ctx context.Context, r Request, options GenerationOptions) (Result, error) {
	if options.At.IsZero() || options.Attempt == "" || options.Record == nil {
		return Result{}, errors.New("invalid generation request")
	}
	return e.run(ctx, r, false, &options)
}
func (e *Engine) run(ctx context.Context, r Request, mirror bool, gen *GenerationOptions) (Result, error) {
	if r.ID == 0 {
		return Result{}, errors.New("missing job ID")
	}
	if _, busy := e.active.LoadOrStore(r.ID, true); busy {
		return Result{}, ErrBusy
	}
	defer e.active.Delete(r.ID)
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	provider, err := source.New(r.Source)
	if err != nil {
		return Result{}, err
	}
	if err = provider.Validate(); err != nil {
		return Result{}, err
	}
	if gen != nil {
		return generate(ctx, r, *gen)
	}
	return copySource(ctx, r, mirror)
}

type stats struct{ files, dirs, bytes uint64 }

// Parse only the final C-locale summary, never filenames or stderr.
// The source root is counted once by rsync.
func parseStats(text string) (stats, error) {
	var s stats
	_, tail, ok := strings.Cut(text, "Number of files: ")
	if !ok {
		return s, ErrStats
	}
	line, tail, ok := strings.Cut(tail, "\n")
	if !ok {
		return s, ErrStats
	}
	_, counts, ok := strings.Cut(line, " (")
	if !ok || !strings.HasSuffix(counts, ")") {
		return s, ErrStats
	}
	for _, pair := range strings.Split(strings.TrimSuffix(counts, ")"), ", ") {
		key, value, ok := strings.Cut(pair, ": ")
		n, err := strconv.ParseUint(strings.ReplaceAll(value, ",", ""), 10, 64)
		if !ok || err != nil {
			return stats{}, ErrStats
		}
		switch key {
		case "reg":
			s.files = n
		case "dir":
			s.dirs = n
		}
	}
	_, tail, ok = strings.Cut(tail, "\nTotal transferred file size: ")
	raw, _, end := strings.Cut(tail, " bytes\n")
	n, err := strconv.ParseUint(strings.ReplaceAll(raw, ",", ""), 10, 64)
	if !ok || !end || err != nil || s.dirs == 0 {
		return stats{}, ErrStats
	}
	s.bytes = n
	return s, nil
}
