package jobs

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/drdevilster-wq/backuppanelGO/internal/config"
	"github.com/drdevilster-wq/backuppanelGO/internal/transfer"
)

func TestLatestSlotUTC(t *testing.T) {
	daily := scheduled(example()).Schedule
	weekly := daily
	kind, day := config.Weekly, "monday"
	weekly.Type, weekly.Weekday = &kind, &day
	for _, tc := range []struct {
		s         config.Schedule
		now, want string
	}{
		{daily, "2026-01-01T00:01:00Z", "2025-12-31T07:00:00Z"},
		{daily, "2026-01-01T12:00:42+05:00", "2026-01-01T07:00:00Z"},
		{weekly, "2026-01-05T06:59:59Z", "2025-12-29T07:00:00Z"},
		{weekly, "2026-01-05T07:00:00Z", "2026-01-05T07:00:00Z"},
		{weekly, "2026-01-11T23:59:59Z", "2026-01-05T07:00:00Z"},
	} {
		now, err := time.Parse(time.RFC3339, tc.now)
		must(t, err)
		slot, _ := latestSlot(tc.s, now)
		if slot.Format(time.RFC3339) != tc.want {
			t.Fatal(tc.now, slot)
		}
	}
}

func schedulerFixture(t *testing.T) (*Service, *memory, time.Time) {
	t.Helper()
	s, m := fixture()
	_, err := s.Create(context.Background(), scheduled(example()))
	must(t, err)
	slot := time.Date(2026, 1, 1, 7, 0, 0, 0, time.UTC)
	since := slot.Add(-time.Hour)
	m.c.Jobs[0].ScheduleSince = &since
	return s, m, slot
}

func TestMissedAndNoReplay(t *testing.T) {
	s, m, at := schedulerFixture(t)
	ctx := context.Background()
	tick := func(now time.Time, n int) []scheduledWork {
		t.Helper()
		b, err := s.claimDue(ctx, now)
		must(t, err)
		must(t, m.c.Validate())
		if len(b) != n {
			t.Fatalf("%v got %d events, want %d", now, len(b), n)
		}
		return b
	}
	tick(at.Add(-time.Second), 0)
	batch := tick(at.AddDate(0, 0, 10).Add(time.Minute), 3)
	for i, w := range batch {
		if w.event.Skip != config.ScheduleMissed || !w.event.Slot.Equal(at.AddDate(0, 0, 8+i)) {
			t.Fatal(w.event)
		}
	}
	if m.c.Jobs[0].ActiveRun != nil || m.c.Jobs[0].LastSuccess != nil {
		t.Fatal("catch-up")
	}
	tick(at.AddDate(0, 0, 10), 0)
	tick(at.AddDate(0, 0, 8), 0)
	next := at.AddDate(0, 0, 11)
	if tick(next, 1)[0].event.Skip != "" {
		t.Fatal("missed current minute")
	}
	tick(next.Add(59*time.Second), 0)
	if _, err := s.InterruptActive(); err != nil {
		t.Fatal(err)
	}
	tick(next.AddDate(0, 0, 1), 0)
}

func TestScheduledOverlapWithPlay(t *testing.T) {
	s, m, at := schedulerFixture(t)
	ctx := context.Background()
	now := time.Now().UTC()
	at = now.Truncate(24 * time.Hour).Add(7 * time.Hour)
	if at.Before(now) {
		at = at.AddDate(0, 0, 1)
	}
	since := now.Add(-time.Minute)
	m.c.Jobs[0].ScheduleSince = &since
	_, r, err := s.Edit(1)
	must(t, err)
	empty := ""
	_, err = s.runGeneration(ctx, r, nil, &empty, func(_ context.Context, _ transfer.Request, _ transfer.GenerationOptions) (transfer.Result, error) {
		for i := 0; i < 4; i++ {
			batch, e := s.claimDue(ctx, at.AddDate(0, 0, i))
			must(t, e)
			if len(batch) != 1 || batch[0].event.Skip != config.AlreadyRunning {
				t.Fatal("missed overlap")
			}
			must(t, m.c.Validate())
		}
		return transfer.Result{}, nil
	})
	must(t, err)
	must(t, m.c.Validate())
	j := m.c.Jobs[0]
	if len(j.LastRuns) != 3 || j.LastSuccess == nil || j.ActiveRun != nil || j.LastRuns[0].Reason != config.AlreadyRunning {
		t.Fatal("history window")
	}
}

func TestSchedulerDisabledBusyAndFailure(t *testing.T) {
	ctx := context.Background()
	s, m, at := schedulerFixture(t)
	j := &m.c.Jobs[0]
	j.Schedule.Enabled = false
	b, err := s.claimDue(ctx, at)
	must(t, err)
	if len(b) != 0 || j.LastScheduledAt != nil {
		t.Fatal("disabled")
	}
	j.Schedule.Enabled = true
	j.ScheduleSince = nil
	b, err = s.claimDue(ctx, at.Add(time.Hour))
	must(t, err)
	if len(b) != 0 || j.ScheduleSince == nil {
		t.Fatal("invented history")
	}
	next := at.AddDate(0, 0, 1)
	m.fail = errors.New("write failure")
	if b, err = s.claimDue(ctx, next); err == nil || len(b) != 0 {
		t.Fatal("dispatch on write failure")
	}
	m.fail = nil
	s.reservations.Store(uint64(1), "compare")
	b, err = s.claimDue(ctx, next)
	must(t, err)
	if len(b) != 1 || b[0].event.Skip != config.AlreadyRunning || j.ActiveRun != nil {
		t.Fatal("comparison overlap")
	}
	s.reservations.Delete(uint64(1))
	b, err = s.claimDue(ctx, next)
	must(t, err)
	if len(b) > 0 {
		t.Fatal("delayed retry")
	}
}

func TestSchedulerParallelAndMidnight(t *testing.T) {
	s, m, _ := schedulerFixture(t)
	ctx := context.Background()
	d := scheduled(example())
	d.Destination.Path = "/mnt/test/second"
	_, err := s.Create(ctx, d)
	must(t, err)
	at := time.Date(2026, 1, 1, 23, 59, 0, 0, time.UTC)
	since := at.Add(-time.Hour)
	for i := range m.c.Jobs {
		*m.c.Jobs[i].Schedule.TimeUTC = "23:59"
		m.c.Jobs[i].ScheduleSince = &since
	}
	batch, err := s.claimDue(ctx, at.Add(time.Second))
	must(t, err)
	if len(batch) != 2 || activeBackups(m.c) != 2 {
		t.Fatal("admission")
	}
	var wg sync.WaitGroup
	events := make(chan ScheduleEvent, 4)
	arrived := make(chan uint64, 2)
	release := make(chan struct{})
	s.dispatch(ctx, batch, func(_ context.Context, r transfer.Request, opt transfer.GenerationOptions) (transfer.Result, error) {
		arrived <- r.ID
		<-release
		if !opt.At.Equal(at) || opt.ExpectedOldest != nil {
			return transfer.Result{}, ErrStale
		}
		name := opt.At.Format("2006-01-02_1504")
		return transfer.Result{Generation: name}, opt.Record(config.Copying, name)
	}, func(e ScheduleEvent) { events <- e }, &wg)
	for i := 0; i < 2; i++ {
		select {
		case <-arrived:
		case <-time.After(2 * time.Second):
			close(release)
			t.Fatal("serialized launches")
		}
	}
	close(release)
	wg.Wait()
	if len(events) != 4 {
		t.Fatal("journal")
	}
	close(events)
	for e := range events {
		if e.Err != nil || e.Result != nil && e.Result.Generation != "2026-01-01_2359" {
			t.Fatal(e.Err)
		}
	}
	must(t, m.c.Validate())
	for _, j := range m.c.Jobs {
		if j.LastSuccess == nil || j.LastRuns[0].Result != config.Success || j.ActiveRun != nil {
			t.Fatal(j.LastRuns)
		}
	}
}

func TestScheduleChangeDoesNotBackfillDisabledTime(t *testing.T) {
	s, m, _ := schedulerFixture(t)
	ctx := context.Background()
	d, r, err := s.Edit(1)
	must(t, err)
	d.Schedule.Enabled = false
	_, err = s.Update(ctx, r, d)
	must(t, err)
	d, r, err = s.Edit(1)
	must(t, err)
	d.Schedule.Enabled = true
	past := time.Now().UTC().Add(-2 * time.Minute).Format("15:04")
	d.Schedule.TimeUTC = &past
	_, err = s.Update(ctx, r, d)
	must(t, err)
	b, err := s.claimDue(ctx, time.Now())
	must(t, err)
	if len(b) != 0 || len(m.c.Jobs[0].LastRuns) != 0 {
		t.Fatal("disabled period recorded")
	}
}

func TestPlayCompletesBelowScheduleSkip(t *testing.T) {
	ctx := context.Background()
	s, m, _ := schedulerFixture(t)
	now := time.Now().UTC()
	slot := now.Add(2 * time.Minute).Truncate(time.Minute)
	*m.c.Jobs[0].Schedule.TimeUTC = slot.Format("15:04")
	since := now.Add(-time.Minute)
	m.c.Jobs[0].ScheduleSince = &since
	_, r, err := s.Edit(1)
	must(t, err)
	empty := ""
	_, err = s.runGeneration(ctx, r, nil, &empty, func(context.Context, transfer.Request, transfer.GenerationOptions) (transfer.Result, error) {
		batch, e := s.claimDue(ctx, slot)
		must(t, e)
		if len(batch) != 1 || batch[0].event.Skip != config.AlreadyRunning {
			t.Fatal("skip missing")
		}
		return transfer.Result{}, nil
	})
	must(t, err)
	must(t, m.c.Validate())
	j := m.c.Jobs[0]
	if len(j.LastRuns) != 2 || j.LastRuns[0].Reason != config.AlreadyRunning || j.LastRuns[1].Result != config.Success || j.LastSuccess == nil || !j.LastScheduledAt.Equal(slot) {
		t.Fatal("wrong history order")
	}
}

func TestMinuteRolloverDuringAdmission(t *testing.T) {
	start := time.Date(2026, 12, 31, 23, 59, 59, 0, time.UTC)
	if nextTickDelay(start, start.Add(2*time.Second)) != 0 {
		t.Fatal("skipped midnight")
	}
	if nextTickDelay(start, start.Add(300*time.Millisecond)) != 700*time.Millisecond {
		t.Fatal("time drift")
	}
	if nextTickDelay(start, start.Add(-time.Hour)) != time.Minute {
		t.Fatal("clock rollback")
	}
}
