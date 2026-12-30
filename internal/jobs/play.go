package jobs

import (
	"context"
	"errors"
	"reflect"

	"github.com/drdevilster-wq/backuppanelGO/internal/config"
	"github.com/drdevilster-wq/backuppanelGO/internal/transfer"
)

var ErrRunSave = errors.New("could not save backup result")

type PlayPlan struct {
	Name     string       `json:"name"`
	Source   PublicSource `json:"source"`
	Revision string       `json:"revision"`
	Mode     config.Mode  `json:"mode"`
	Path     string       `json:"path"`
	UUID     string       `json:"uuid"`
	Running  int          `json:"running"`
	Oldest   string       `json:"oldest"`
}

type playAdmission struct {
	running int
	started func(string)
}

func activeBackups(c config.Config) int {
	count := 0
	for _, j := range c.Jobs {
		if j.ActiveRun != nil {
			count++
		}
	}
	return count
}

func (s *Service) playPlan(ctx context.Context, id uint64) (PlayPlan, Revision, error) {
	var p PlayPlan
	var r Revision
	c, err := s.store.Snapshot()
	if err != nil {
		return p, r, err
	}
	i, err := find(c, id)
	if err != nil {
		return p, r, err
	}
	j := c.Jobs[i]
	if _, busy := s.reservations.Load(id); busy || j.ActiveRun != nil {
		return p, r, ErrActive
	}
	if j.Blocked || j.Recovery != nil {
		return p, r, ErrBlocked
	}
	r.job = j
	p = PlayPlan{Name: j.Name, Source: Public(j.Source), Mode: j.Mode, Path: j.Destination.Path, UUID: j.Destination.UUID, Running: activeBackups(c)}
	p.Revision, err = revisionTag(j)
	if err == nil && j.Mode == config.Scheduled {
		p.Oldest, err = s.RotationCandidate(ctx, r)
	}
	return p, r, err
}

func (s *Service) PlayPlan(ctx context.Context, id uint64) (PlayPlan, error) {
	p, _, err := s.playPlan(ctx, id)
	return p, err
}

// started is called exactly once after the active attempt has been persisted.
// Recheck the number of running jobs inside the same update that claims this ID.
func (s *Service) Play(ctx context.Context, id uint64, confirmed PlayPlan, started func(string)) (transfer.Result, error) {
	p, r, err := s.playPlan(ctx, id)
	if err != nil {
		return transfer.Result{}, err
	}
	if !reflect.DeepEqual(confirmed, p) || started == nil {
		return transfer.Result{}, ErrStale
	}
	r.play = &playAdmission{running: p.Running, started: started}
	if p.Mode == config.Manual {
		return s.RunManual(ctx, r, true)
	}
	return s.RunGeneration(ctx, r, nil, &p.Oldest)
}
