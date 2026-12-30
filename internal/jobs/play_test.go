package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/drdevilster-wq/backuppanelGO/internal/config"
	"github.com/drdevilster-wq/backuppanelGO/internal/transfer"
)

func TestPlayConfirmation(t *testing.T) {
	s, m := fixture()
	ctx := context.Background()
	d := example()
	_, err := s.Create(ctx, d)
	must(t, err)
	d.Destination.Path = "/mnt/test/other"
	_, err = s.Create(ctx, d)
	must(t, err)
	p, r, err := s.playPlan(ctx, 1)
	must(t, err)
	raw, err := json.Marshal(p)
	must(t, err)
	if strings.Contains(string(raw), "hidden-marker") || p.Running != 0 {
		t.Fatal("wrong preview")
	}
	bad := p
	bad.Path = "/mnt/changed"
	never := func(string) { t.Fatal("unexpected start") }
	if _, err = s.Play(ctx, 1, bad, never); !errors.Is(err, ErrStale) {
		t.Fatal(err)
	}
	m.c.Jobs[0].Source.SMB.Password = "new-password"
	if _, err = s.Play(ctx, 1, p, never); !errors.Is(err, ErrStale) {
		t.Fatal(err)
	}
	m.c.Jobs[0].Source.SMB.Password = "hidden-marker"
	_, r2, err := s.Edit(2)
	must(t, err)
	_, err = s.runManual(ctx, r2, true, func(ctx context.Context, _ transfer.Request, _ bool) (transfer.Result, error) {
		r.play = &playAdmission{running: 0, started: never}
		if _, err = s.RunManual(ctx, r, true); !errors.Is(err, ErrStale) {
			t.Fatal("concurrent change accepted", err)
		}
		p, r, err = s.playPlan(ctx, 1)
		must(t, err)
		if p.Running != 1 {
			t.Fatal(p.Running)
		}
		var attempt string
		r.play = &playAdmission{running: 1, started: func(id string) {
			if m.c.Jobs[0].ActiveRun == nil || m.c.Jobs[0].ActiveRun.ID != id {
				t.Fatal("acknowledged before persistence")
			}
			attempt = id
		}}
		_, err = s.runManual(ctx, r, true, func(context.Context, transfer.Request, bool) (transfer.Result, error) {
			if attempt == "" || activeBackups(m.c) != 2 {
				t.Fatal("missing admission")
			}
			if _, e := s.PlayPlan(ctx, 1); !errors.Is(e, ErrActive) {
				t.Fatal(e)
			}
			return transfer.Result{}, nil
		})
		must(t, err)
		if _, err = s.Play(ctx, 1, p, never); !errors.Is(err, ErrStale) {
			t.Fatal("replayed preview", err)
		}
		return transfer.Result{}, nil
	})
	must(t, err)
	must(t, m.c.Validate())
}

func TestPlayDisabledSchedule(t *testing.T) {
	ctx := context.Background()
	s, m := fixture()
	d := scheduled(example())
	d.Schedule.Enabled = false
	_, err := s.Create(ctx, d)
	must(t, err)
	at := time.Now().UTC().Add(-time.Hour)
	m.c.Jobs[0].LastScheduledAt = &at
	_, r, err := s.Edit(1)
	must(t, err)
	oldest := "2026-01-02_0300"
	started := false
	r.play = &playAdmission{started: func(id string) { started = id != "" }}
	_, err = s.runGeneration(ctx, r, nil, &oldest, func(_ context.Context, _ transfer.Request, opt transfer.GenerationOptions) (transfer.Result, error) {
		if !started || opt.ExpectedOldest == nil || *opt.ExpectedOldest != oldest {
			t.Fatal("rotation not confirmed")
		}
		return transfer.Result{Empty: true}, nil
	})
	must(t, err)
	j := m.c.Jobs[0]
	if !j.LastScheduledAt.Equal(at) || j.Schedule.Enabled || j.LastRuns[0].Reason != config.SourceEmpty || j.LastRuns[0].Trigger != config.Play {
		t.Fatal("schedule changed")
	}
	must(t, m.c.Validate())
}
