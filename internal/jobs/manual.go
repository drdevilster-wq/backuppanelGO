package jobs

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"strconv"
	"time"

	"github.com/drdevilster-wq/backuppanelGO/internal/config"
	"github.com/drdevilster-wq/backuppanelGO/internal/target"
	"github.com/drdevilster-wq/backuppanelGO/internal/transfer"
)

var ErrBlocked = errors.New("job requires manual review")

type mirrorFunc func(context.Context, transfer.Request, bool) (transfer.Result, error)

// RunManual executes a confirmed mirror of exactly the saved revision.
// The caller owns the service context (independent of a browser request).
func (s *Service) RunManual(ctx context.Context, r Revision, confirmed bool) (transfer.Result, error) {
	return s.runManual(ctx, r, confirmed, s.engine.Mirror)
}

func (s *Service) runManual(ctx context.Context, r Revision, confirmed bool, mirror mirrorFunc) (transfer.Result, error) {
	if !confirmed {
		return transfer.Result{}, ErrConfirm
	}
	if r.job.Mode != config.Manual {
		return transfer.Result{}, ErrTransition
	}
	var key [16]byte
	if _, err := rand.Read(key[:]); err != nil {
		return transfer.Result{}, err
	}
	var req transfer.Request
	var run config.Run
	err := s.store.Update(func(c *config.Config) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if _, busy := s.reservations.Load(r.job.ID); busy {
			return ErrActive
		}
		i, err := r.current(*c)
		if err != nil {
			return err
		}
		j := &c.Jobs[i]
		if j.Blocked {
			return ErrBlocked
		}
		now := time.Now().UTC()
		run = config.Run{ID: hex.EncodeToString(key[:]), Trigger: config.Play, EventAt: now, StartedAt: &now, Result: config.Running}
		j.ActiveRun = &config.ActiveRun{Run: run, Phase: config.Copying}
		j.LastRuns = []config.Run{run}
		req = transfer.Request{ID: j.ID, Source: j.Source, Destination: request(*c, *j)}
		return nil
	})
	if err != nil {
		return transfer.Result{}, err
	}
	if r.play != nil {
		r.play.started(run.ID)
	}
	result, copyErr := mirror(ctx, req, confirmed)
	// Finalize even on cancellation. If publication fails, the persisted
	// active run is the recovery record and prevents a duplicate start.
	saveErr := s.store.Update(func(c *config.Config) error {
		i, err := find(*c, req.ID)
		if err != nil {
			return err
		}
		j := &c.Jobs[i]
		if j.ActiveRun == nil || j.ActiveRun.ID != run.ID {
			return ErrStale
		}
		now := time.Now().UTC()
		run.FinishedAt = &now
		switch {
		case copyErr != nil:
			run.Result, run.Reason = mirrorFailure(copyErr)
			j.Blocked = config.ShouldBlock(run.Result, run.Reason)
			if j.Blocked && !errors.Is(copyErr, target.ErrPBSPreflight) && run.Reason != "uuid_mismatch" && run.Reason != "target_missing" {
				j.Recovery = j.ActiveRun
			}
		case result.Empty:
			run.Result, run.Reason = config.Skipped, config.SourceEmpty
			run.StartedAt, run.FinishedAt = nil, nil
		default:
			run.Result = config.Success
			j.LastSuccess = &now
		}
		j.LastRuns = []config.Run{run}
		j.ActiveRun = nil
		return nil
	})
	if saveErr != nil {
		return result, errors.Join(ErrRunSave, copyErr, saveErr)
	}
	return result, copyErr
}

func mirrorFailure(err error) (config.Outcome, config.Reason) {
	var exit *transfer.Failure
	switch {
	case errors.Is(err, context.Canceled):
		return config.Interrupted, "cancelled"
	case errors.Is(err, target.ErrPBSConflict):
		return config.Failed, "pbs_conflict"
	case errors.Is(err, target.ErrUUIDChanged):
		return config.Failed, "uuid_mismatch"
	case errors.Is(err, target.ErrFolderMissing):
		return config.Failed, "target_missing"
	case errors.Is(err, target.ErrUnmounted):
		return config.Failed, config.DiskUnmounted
	case errors.Is(err, transfer.ErrSMBSource):
		return config.Failed, "smb_source_unavailable"
	case errors.Is(err, transfer.ErrSpace):
		return config.Failed, "insufficient_space"
	case errors.As(err, &exit) && exit.Code >= 0:
		return config.Failed, config.Reason("rsync_" + strconv.Itoa(exit.Code))
	default:
		return config.Failed, "mirror_failed"
	}
}
