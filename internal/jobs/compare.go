package jobs

import (
	"context"

	"github.com/drdevilster-wq/backuppanelGO/internal/config"
	"github.com/drdevilster-wq/backuppanelGO/internal/transfer"
)

type compareFunc func(context.Context, transfer.Request, bool, bool) (transfer.Comparison, error)

func (s *Service) Compare(ctx context.Context, id uint64) (transfer.Comparison, error) {
	return s.compare(ctx, id, s.engine.Compare)
}

func (s *Service) compare(ctx context.Context, id uint64, run compareFunc) (transfer.Comparison, error) {
	var empty transfer.Comparison
	if _, busy := s.measurements.LoadOrStore(id, true); busy {
		return empty, ErrMeasuring
	}
	defer s.measurements.Delete(id)
	// Serialize admission with editor changes, never the scan itself.
	s.writes.Lock()
	_, busy := s.reservations.LoadOrStore(id, "compare")
	s.writes.Unlock()
	if busy {
		return empty, ErrActive
	}
	defer s.reservations.Delete(id)
	if err := ctx.Err(); err != nil {
		return empty, err
	}
	c, err := s.store.Snapshot()
	if err != nil {
		return empty, err
	}
	i, err := find(c, id)
	if err != nil {
		return empty, err
	}
	j := c.Jobs[i]
	if j.ActiveRun != nil {
		return empty, ErrActive
	}
	if j.Blocked || j.Recovery != nil {
		return empty, ErrBlocked
	}
	return run(ctx, transfer.Request{ID: id, Source: j.Source, Destination: request(c, j)}, j.Mode == config.Scheduled, j.LastSuccess != nil)
}
