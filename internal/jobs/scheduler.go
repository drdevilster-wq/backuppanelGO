package jobs

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/drdevilster-wq/backuppanelGO/internal/config"
	"github.com/drdevilster-wq/backuppanelGO/internal/transfer"
)

func activateSchedule(j *config.Job) {
	now := time.Now().UTC()
	j.ScheduleSince = &now
}

// latestSlot works in calendar minutes UTC regardless of the host time zone.
// The schedule has already passed config validation.
func latestSlot(s config.Schedule, now time.Time) (time.Time, time.Duration) {
	now = now.UTC()
	clock, _ := time.Parse("15:04", *s.TimeUTC)
	at := time.Date(now.Year(), now.Month(), now.Day(), clock.Hour(), clock.Minute(), 0, 0, time.UTC)
	interval := 24 * time.Hour
	if *s.Type == config.Weekly {
		interval *= 7
		for !strings.EqualFold(at.Weekday().String(), *s.Weekday) {
			at = at.AddDate(0, 0, -1)
		}
	}
	if at.After(now) {
		at = at.Add(-interval)
	}
	return at, interval
}

func pushEvent(j *config.Job, run config.Run) {
	j.LastRuns = append([]config.Run{run}, j.LastRuns...)
	if len(j.LastRuns) > j.HistoryLimit() {
		j.LastRuns = j.LastRuns[:j.HistoryLimit()]
	}
}

// ScheduleEvent intentionally contains neither source configuration nor secrets.
type ScheduleEvent struct {
	ID      uint64
	Attempt string
	Slot    time.Time
	Skip    config.Reason
	Result  *transfer.Result
	Err     error
}

type scheduledWork struct {
	event      ScheduleEvent
	request    transfer.Request
	run        config.Run
	hasSuccess bool
}

var errNoScheduleChange = errors.New("no scheduler state change")

// Claim all due IDs atomically. No filesystem discovery, network I/O or
// goroutines inside Update. A failed commit must never dispatch a copy.
func (s *Service) claimDue(ctx context.Context, now time.Time) ([]scheduledWork, error) {
	var batch []scheduledWork
	err := s.store.Update(func(c *config.Config) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		// Read the wall clock after acquiring the store mutex. A simultaneous
		// Play may just have recorded a later start while we were waiting.
		if now.IsZero() {
			now = time.Now()
		}
		now = now.UTC()
		minute := now.Truncate(time.Minute)
		changed := false
		for i := range c.Jobs {
			j := &c.Jobs[i]
			if !j.AutomaticEnabled() {
				continue
			}
			if j.ScheduleSince == nil {
				// Before the scheduler existed there was no recorded activation date.
				j.ScheduleSince = &minute
				changed = true
			}
			latest, interval := latestSlot(j.Schedule, minute)
			if latest.Before(*j.ScheduleSince) || j.LastScheduledAt != nil && !latest.After(*j.LastScheduledAt) {
				continue
			}
			// A long outage only needs the slots that can fit in the history window.
			for offset := j.HistoryLimit() - 1; offset >= 0; offset-- {
				at := latest.Add(-time.Duration(offset) * interval)
				if at.Before(*j.ScheduleSince) || j.LastScheduledAt != nil && !at.After(*j.LastScheduledAt) {
					continue
				}
				var key [16]byte
				if _, err := rand.Read(key[:]); err != nil {
					return err
				}
				event := ScheduleEvent{ID: j.ID, Attempt: hex.EncodeToString(key[:]), Slot: at}
				_, busy := s.reservations.Load(j.ID)
				switch {
				case j.ActiveRun != nil:
					event.Skip = config.AlreadyRunning
				case at.Before(minute):
					event.Skip = config.ScheduleMissed
				case busy:
					event.Skip = config.AlreadyRunning
				}
				eventAt := now
				if len(j.LastRuns) > 0 && eventAt.Before(j.LastRuns[0].EventAt) {
					eventAt = j.LastRuns[0].EventAt
				}
				run := config.Run{ID: event.Attempt, Trigger: config.Timer, EventAt: eventAt, ScheduledAt: &at, Result: config.Skipped, Reason: event.Skip}
				work := scheduledWork{event: event}
				if event.Skip == "" {
					run.Result, run.StartedAt = config.Running, &eventAt
					j.ActiveRun = &config.ActiveRun{Run: run, Phase: config.Checking}
					work.request = transfer.Request{ID: j.ID, Source: j.Source, Destination: request(*c, *j)}
					work.hasSuccess = j.LastSuccess != nil
					work.run = run
				}
				j.LastScheduledAt = &at
				pushEvent(j, run)
				batch = append(batch, work)
				changed = true
			}
		}
		if !changed {
			return errNoScheduleChange
		}
		return nil
	})
	if errors.Is(err, errNoScheduleChange) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return batch, nil
}

func (s *Service) dispatch(ctx context.Context, batch []scheduledWork, generate generationFunc, report func(ScheduleEvent), workers *sync.WaitGroup) {
	for _, work := range batch {
		report(work.event)
		if work.event.Skip != "" {
			continue
		}
		workers.Add(1)
		go func() {
			defer workers.Done()
			e := work.event
			opt := transfer.GenerationOptions{At: e.Slot, Attempt: e.Attempt, HasSuccess: work.hasSuccess}
			result, err := s.executeGeneration(ctx, work.request, work.run, opt, generate)
			e.Result, e.Err = &result, err
			report(e)
		}()
	}
}

// Anchor the next tick to the minute we began checking. If a config
// sync or journal write crossed the boundary, check again immediately.
func nextTickDelay(began, finished time.Time) time.Duration {
	next := began.UTC().Truncate(time.Minute).Add(time.Minute)
	return min(time.Minute, max(time.Duration(0), next.Sub(finished)))
}

// RunScheduler is owned by the service, including its in-flight copies.
func (s *Service) RunScheduler(ctx context.Context, storage sync.Locker, report func(ScheduleEvent)) {
	var workers sync.WaitGroup
	defer workers.Wait()
	for ctx.Err() == nil {
		storage.Lock()
		began := time.Now()
		batch, err := s.claimDue(ctx, time.Time{})
		storage.Unlock()
		if err != nil {
			if ctx.Err() == nil {
				report(ScheduleEvent{Err: err})
			}
		} else {
			s.dispatch(ctx, batch, s.engine.Generation, report, &workers)
		}
		timer := time.NewTimer(nextTickDelay(began, time.Now()))
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}
