package jobs

import (
	"context"
	"errors"
	"github.com/drdevilster-wq/backuppanelGO/internal/smbsource"
	"github.com/drdevilster-wq/backuppanelGO/internal/sshsource"
	"github.com/drdevilster-wq/backuppanelGO/internal/usage"
)

var ErrMeasuring = errors.New("size calculation still running")

// Hold the ID until all I/O and cleanup have actually returned, even after cancellation.
func (s *Service) Measure(ctx context.Context, id uint64) (usage.Totals, error) {
	if _, busy := s.measurements.LoadOrStore(id, true); busy {
		return usage.Totals{}, ErrMeasuring
	}
	defer s.measurements.Delete(id)
	c, err := s.store.Snapshot()
	if err != nil {
		return usage.Totals{}, err
	}
	i, err := find(c, id)
	if err != nil {
		return usage.Totals{}, err
	}
	src := c.Jobs[i].Source
	if a := src.SSH; a != nil {
		return sshsource.Measure(ctx, sshsource.Source{Host: src.Host, Port: a.Port, Login: a.Login, Password: string(a.Password)}, src.Path)
	}
	a := src.SMB
	return smbsource.Measure(ctx, smbsource.Source{Host: src.Host, Share: a.Share, Login: a.Login, Password: string(a.Password)}, src.Path)
}
