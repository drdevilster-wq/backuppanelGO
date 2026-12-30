package jobs

import (
	"context"
	"errors"
	"github.com/drdevilster-wq/backuppanelGO/internal/config"
	"testing"
	"time"
)

func TestRestartAndSkip(t *testing.T) {
	s, m := fixture()
	ctx := context.Background()
	_, err := s.Create(ctx, example())
	must(t, err)
	now := time.Now().UTC()
	previous := now.Add(-time.Hour)
	run := config.Run{ID: "test", Trigger: config.Play, StartedAt: &now, EventAt: now, Result: config.Running}
	j := &m.c.Jobs[0]
	j.LastSuccess = &previous
	j.ActiveRun = &config.ActiveRun{Run: run, Phase: config.Copying}
	j.LastRuns = []config.Run{run}
	must(t, m.c.Validate())
	ids, err := s.InterruptActive()
	must(t, err)
	if ids[1] != "test" || m.c.Jobs[0].LastRuns[0].Result != config.Interrupted {
		t.Fatal(ids)
	}
	ids, err = s.InterruptActive()
	must(t, err)
	if len(ids) != 0 {
		t.Fatal(ids)
	}
	must(t, m.c.Validate())
	p, err := s.RecoveryPlan(ctx, 1)
	must(t, err)
	bad := p
	bad.Attempt = "old"
	if _, err = s.Recover(ctx, 1, bad, "skip"); !errors.Is(err, ErrStale) {
		t.Fatal(err)
	}
	_, rev, err := s.Edit(1)
	must(t, err)
	if err = s.Delete(ctx, rev, true); !errors.Is(err, ErrBlocked) {
		t.Fatal(err)
	}
	_, err = s.Recover(ctx, 1, p, "skip")
	must(t, err)
	must(t, m.c.Validate())
	j = &m.c.Jobs[0]
	if j.Blocked || j.Recovery != nil || j.ActiveRun != nil || j.LastRuns[0].Reason != config.OperatorSkip || !j.LastSuccess.Equal(previous) {
		t.Fatal("incorrect skip")
	}
	if _, err = s.Recover(ctx, 1, p, "skip"); !errors.Is(err, ErrStale) {
		t.Fatal(err)
	}
}
