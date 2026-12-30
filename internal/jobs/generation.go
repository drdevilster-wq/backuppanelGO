package jobs

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"time"

	"github.com/drdevilster-wq/backuppanelGO/internal/config"
	"github.com/drdevilster-wq/backuppanelGO/internal/transfer"
)

// RotationCandidate is the exact generation to name in the Play warning.
func (s *Service) RotationCandidate(ctx context.Context, r Revision) (string, error) {
	c, err := s.store.Snapshot()
	if err != nil {
		return "", err
	}
	if _, err = r.current(c); err != nil {
		return "", err
	}
	j := r.job
	if j.Mode != config.Scheduled {
		return "", ErrTransition
	}
	return transfer.Oldest(ctx, transfer.Request{ID: j.ID, Destination: request(c, j)}, j.LastSuccess != nil)
}

type generationFunc func(context.Context, transfer.Request, transfer.GenerationOptions) (transfer.Result, error)

// RunGeneration accepts either a timer instant or the confirmed oldest
// generation for Play (empty string means no retirement).
func (s *Service) RunGeneration(ctx context.Context, r Revision, scheduled *time.Time, confirmed *string) (transfer.Result, error) {
	return s.runGeneration(ctx, r, scheduled, confirmed, s.engine.Generation)
}

func (s *Service) runGeneration(ctx context.Context, r Revision, scheduled *time.Time, confirmed *string, generate generationFunc) (transfer.Result, error) {
	if r.job.Mode != config.Scheduled {
		return transfer.Result{}, ErrTransition
	}
	if (scheduled == nil) == (confirmed == nil) {
		return transfer.Result{}, ErrConfirm
	}
	var key [16]byte
	if _, err := rand.Read(key[:]); err != nil {
		return transfer.Result{}, err
	}
	var req transfer.Request
	var run config.Run
	opt := transfer.GenerationOptions{Attempt: hex.EncodeToString(key[:]), ExpectedOldest: clone(confirmed), HasSuccess: r.job.LastSuccess != nil}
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
		opt.At = now
		run = config.Run{ID: opt.Attempt, Trigger: config.Play, EventAt: now, StartedAt: &now, Result: config.Running}
		if scheduled != nil {
			at := scheduled.UTC()
			if !j.AutomaticEnabled() || at.IsZero() || j.LastScheduledAt != nil && !at.After(*j.LastScheduledAt) {
				return ErrStale
			}
			opt.At = at
			run.Trigger, run.ScheduledAt = config.Timer, &at
			j.LastScheduledAt = &at
		}
		j.ActiveRun = &config.ActiveRun{Run: run, Phase: config.Checking}
		pushEvent(j, run)
		req = transfer.Request{ID: j.ID, Source: j.Source, Destination: request(*c, *j)}
		return nil
	})
	if err != nil {
		return transfer.Result{}, err
	}
	if r.play != nil {
		r.play.started(run.ID)
	}
	return s.executeGeneration(ctx, req, run, opt, generate)
}

func (s *Service) executeGeneration(ctx context.Context, req transfer.Request, run config.Run, opt transfer.GenerationOptions, generate generationFunc) (transfer.Result, error) {
	update := func(change func(*config.Job)) error {
		return s.store.Update(func(c *config.Config) error {
			i, err := find(*c, req.ID)
			if err != nil {
				return err
			}
			j := &c.Jobs[i]
			if j.ActiveRun == nil || j.ActiveRun.ID != run.ID {
				return ErrStale
			}
			change(j)
			return nil
		})
	}
	opt.Record = func(p config.Phase, name string) error {
		return update(func(j *config.Job) { j.ActiveRun.Phase = p; j.ActiveRun.Target = name })
	}
	result, copyErr := generate(ctx, req, opt)
	saveErr := update(func(j *config.Job) {
		now := time.Now().UTC()
		if now.Before(*run.StartedAt) {
			now = *run.StartedAt
		}
		run.FinishedAt = &now
		switch {
		case copyErr != nil:
			run.Result, run.Reason = mirrorFailure(copyErr)
			if run.Reason == "mirror_failed" {
				run.Reason = "generation_failed"
			}
			if errors.Is(copyErr, transfer.ErrLayout) {
				run.Reason = "generation_layout"
			}
			if errors.Is(copyErr, transfer.ErrRotationChanged) {
				run.Reason = "rotation_changed"
			}
			j.Blocked = config.ShouldBlock(run.Result, run.Reason)
			// Only a preflight failure can be resolved by selecting another root.
			if j.Blocked && !(j.ActiveRun.Phase == config.Checking && bindingReason(run.Reason)) {
				j.Recovery = j.ActiveRun
			}
		case result.Empty:
			run.Result, run.Reason = config.Skipped, config.SourceEmpty
			run.StartedAt, run.FinishedAt = nil, nil
		default:
			run.Result = config.Success
			j.LastSuccess = &now
		}
		replaceRun(j, run)
		j.ActiveRun = nil
	})
	if saveErr != nil {
		return result, errors.Join(ErrRunSave, copyErr, saveErr)
	}
	return result, copyErr
}
