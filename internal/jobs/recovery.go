package jobs

import (
	"context"
	"errors"
	"reflect"
	"time"

	"github.com/drdevilster-wq/backuppanelGO/internal/config"
	"github.com/drdevilster-wq/backuppanelGO/internal/transfer"
)

var ErrRecoverySave = errors.New("cannot persist recovery result")

func replaceRun(j *config.Job, run config.Run) {
	for i := range j.LastRuns {
		if j.LastRuns[i].ID == run.ID {
			j.LastRuns[i] = run
			return
		}
	}
	// A long attempt can have fallen out of the three most recent events.
}

// InterruptActive runs once, before serving requests. No source connections,
// filesystem changes on backup disks, automatic retries or rotation.
func (s *Service) InterruptActive() (map[uint64]string, error) {
	c, err := s.store.Snapshot()
	if err != nil {
		return nil, err
	}
	pending := map[uint64]string{}
	for _, j := range c.Jobs {
		if j.ActiveRun != nil {
			pending[j.ID] = j.ActiveRun.ID
		}
	}
	if len(pending) == 0 {
		return pending, nil
	}
	err = s.store.Update(func(c *config.Config) error {
		for i := range c.Jobs {
			j := &c.Jobs[i]
			a := j.ActiveRun
			if a == nil {
				continue
			}
			if a.ID != pending[j.ID] {
				return ErrStale
			}
			now := time.Now().UTC()
			if now.Before(*a.StartedAt) {
				now = *a.StartedAt
			}
			run := a.Run
			run.Result, run.Reason, run.FinishedAt = config.Interrupted, "restart", &now
			replaceRun(j, run)
			j.Recovery, j.ActiveRun, j.Blocked = a, nil, true
		}
		return nil
	})
	return pending, err
}

func (s *Service) pending(id uint64) (transfer.RecoveryRequest, config.Job, error) {
	var r transfer.RecoveryRequest
	c, err := s.store.Snapshot()
	if err != nil {
		return r, config.Job{}, err
	}
	i, err := find(c, id)
	if err != nil {
		return r, config.Job{}, err
	}
	j := c.Jobs[i]
	if j.ActiveRun != nil {
		return r, j, ErrActive
	}
	if j.Recovery == nil || !j.Blocked {
		return r, j, ErrStale
	}
	r.Request = transfer.Request{ID: id, Source: j.Source, Destination: request(c, j)}
	r.Run = *j.Recovery
	r.HasSuccess = j.LastSuccess != nil
	return r, j, nil
}

func (s *Service) RecoveryPlan(ctx context.Context, id uint64) (transfer.RecoveryPlan, error) {
	r, j, err := s.pending(id)
	if err != nil {
		return transfer.RecoveryPlan{}, err
	}
	if j.Mode == config.Manual {
		return transfer.RecoveryPlan{Attempt: r.Run.ID, Kind: "mirror"}, nil
	}
	return transfer.InspectRecovery(ctx, r)
}

func (s *Service) Recover(ctx context.Context, id uint64, p transfer.RecoveryPlan, action string) (transfer.Result, error) {
	r, original, err := s.pending(id)
	if err != nil {
		return transfer.Result{}, err
	}
	if p.Attempt != r.Run.ID {
		return transfer.Result{}, ErrStale
	}
	if !p.Allows(action) {
		return transfer.Result{}, ErrConfirm
	}
	if original.Mode == config.Manual {
		if p != (transfer.RecoveryPlan{Attempt: r.Run.ID, Kind: "mirror"}) {
			return transfer.Result{}, ErrConfirm
		}
	} else {
		actual, err := transfer.InspectRecovery(ctx, r)
		if err != nil {
			return transfer.Result{}, err
		}
		if actual != p {
			return transfer.Result{}, ErrStale
		}
	}
	if err = ctx.Err(); err != nil {
		return transfer.Result{}, err
	}
	err = s.store.Update(func(c *config.Config) error {
		i, err := find(*c, id)
		if err != nil {
			return err
		}
		j := &c.Jobs[i]
		if !reflect.DeepEqual(*j, original) {
			return ErrStale
		}
		j.ActiveRun, j.Recovery = j.Recovery, nil
		replaceRun(j, j.ActiveRun.Run)
		return nil
	})
	if err != nil {
		return transfer.Result{}, err
	}
	update := func(change func(*config.Job)) error {
		return s.store.Update(func(c *config.Config) error {
			i, err := find(*c, id)
			if err != nil {
				return err
			}
			j := &c.Jobs[i]
			if j.ActiveRun == nil || j.ActiveRun.ID != r.Run.ID {
				return ErrStale
			}
			change(j)
			return nil
		})
	}
	var result transfer.Result
	if original.Mode == config.Manual {
		if action == "resume" {
			result, err = s.engine.Mirror(ctx, r.Request, true)
		}
	} else {
		at := r.Run.EventAt
		if r.Run.ScheduledAt != nil {
			at = *r.Run.ScheduledAt
		}
		opt := transfer.GenerationOptions{At: at, Attempt: r.Run.ID, HasSuccess: r.HasSuccess, Record: func(phase config.Phase, name string) error {
			return update(func(j *config.Job) { j.ActiveRun.Phase = phase; j.ActiveRun.Target = name })
		}}
		result, err = s.engine.Recover(ctx, r, p, action, opt)
	}
	saveErr := update(func(j *config.Job) {
		run := j.ActiveRun.Run
		now := time.Now().UTC()
		if now.Before(*run.StartedAt) {
			now = *run.StartedAt
		}
		run.FinishedAt = &now
		j.Blocked = err != nil
		if j.AutomaticEnabled() {
			activateSchedule(j)
		}
		switch {
		case err != nil:
			j.Recovery = j.ActiveRun
			run.Result, run.Reason = config.Interrupted, "recovery_failed"
			if errors.Is(err, transfer.ErrAwaitRotation) {
				run.Reason = "rotation_pending"
			}
		case action == "skip":
			run.Result, run.Reason = config.Skipped, config.OperatorSkip
			run.StartedAt, run.FinishedAt = nil, nil
		case result.Empty:
			run.Result, run.Reason = config.Skipped, config.SourceEmpty
			run.StartedAt, run.FinishedAt = nil, nil
		default:
			run.Result, run.Reason = config.Success, ""
			j.LastSuccess = &now
		}
		replaceRun(j, run)
		j.ActiveRun = nil
	})
	if saveErr != nil {
		return result, errors.Join(ErrRecoverySave, err, saveErr)
	}
	return result, err
}
