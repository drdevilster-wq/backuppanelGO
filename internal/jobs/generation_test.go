package jobs

import (
	"context"
	"github.com/drdevilster-wq/backuppanelGO/internal/config"
	"github.com/drdevilster-wq/backuppanelGO/internal/transfer"
	"testing"
	"time"
)

func TestGenerationHistory(t *testing.T) {
	ctx := context.Background()
	s, m := fixture()
	_, err := s.Create(ctx, scheduled(example()))
	must(t, err)
	at := time.Date(2026, 1, 2, 23, 59, 0, 0, time.UTC)
	for i := 0; i < 4; i++ {
		_, r, err := s.Edit(1)
		must(t, err)
		_, err = s.runGeneration(ctx, r, &at, nil, func(_ context.Context, req transfer.Request, opt transfer.GenerationOptions) (transfer.Result, error) {
			if !opt.At.Equal(at) || req.ID != 1 {
				t.Fatal("wrong schedule")
			}
			name := at.Format("2006-01-02_1504")
			for _, phase := range []config.Phase{config.Copying, config.Publishing, config.Rotating} {
				must(t, opt.Record(phase, name))
				must(t, m.c.Validate())
			}
			return transfer.Result{Generation: name}, nil
		})
		must(t, err)
		must(t, m.c.Validate())
		at = at.Add(24 * time.Hour)
	}
	j := m.c.Jobs[0]
	if len(j.LastRuns) != 3 || j.LastSuccess == nil || j.ActiveRun != nil || j.LastRuns[0].Result != config.Success {
		t.Fatal(j.LastRuns)
	}
}
