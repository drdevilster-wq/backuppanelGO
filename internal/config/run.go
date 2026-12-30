package config

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
)

type Trigger string

const (
	Play  Trigger = "manual"
	Timer Trigger = "schedule"
)

type Phase string

const (
	Checking   Phase = "checking"
	Copying    Phase = "copying"
	Publishing Phase = "publishing"
	Rotating   Phase = "rotating"
)

type Outcome string

const (
	Running     Outcome = "running"
	Success     Outcome = "success"
	Failed      Outcome = "failed"
	Skipped     Outcome = "skipped"
	Interrupted Outcome = "interrupted"
)

type Reason string

const (
	OperatorSkip   Reason = "operator_skip"
	DiskUnmounted  Reason = "disk_unmounted"
	SourceEmpty    Reason = "source_empty"
	AlreadyRunning Reason = "already_running"
	ScheduleMissed Reason = "schedule_missed"
)

func (r Reason) isSkip() bool {
	return r == OperatorSkip || r == SourceEmpty || r == AlreadyRunning || r == ScheduleMissed
}

// ShouldBlock applies to execution outcomes only. Unknown failures default
// to blocking. Explicit administrator acknowledgement may later clear it.
func ShouldBlock(result Outcome, reason Reason) bool {
	switch result {
	case Failed:
		return reason != DiskUnmounted
	case Success, Running:
		return false
	case Skipped:
		return !reason.isSkip()
	default:
		return true
	}
}

type Run struct {
	ID          string     `json:"id"`
	Trigger     Trigger    `json:"trigger"`
	EventAt     time.Time  `json:"event_at"`
	ScheduledAt *time.Time `json:"scheduled_at"`
	StartedAt   *time.Time `json:"started_at"`
	FinishedAt  *time.Time `json:"finished_at"`
	Result      Outcome    `json:"result"`
	Reason      Reason     `json:"reason"`
}

// ActiveRun is independent of the history window. Target is the final
// generation basename. Staging adds .incomplete, never a user-supplied path.
type ActiveRun struct {
	Run
	Phase  Phase  `json:"phase"`
	Target string `json:"target"`
}

var codeRE = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)
var generationRE = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}_[0-9]{4}(_(0[1-9]|[1-9][0-9]+))?$`)

func utc(t *time.Time) bool {
	if t == nil {
		return true
	}
	_, offset := t.Zone()
	return !t.IsZero() && offset == 0
}
func (r Run) validate(mode Mode) error {
	if strings.TrimSpace(r.ID) == "" || !utc(&r.EventAt) || !utc(r.ScheduledAt) || !utc(r.StartedAt) || !utc(r.FinishedAt) {
		return errors.New("invalid attempt ID or UTC timestamp")
	}
	switch r.Trigger {
	case Play:
		if r.ScheduledAt != nil {
			return errors.New("manual trigger has scheduled time")
		}
	case Timer:
		if mode != Scheduled || r.ScheduledAt == nil {
			return errors.New("missing or unexpected scheduled time")
		}
	default:
		return errors.New("invalid trigger")
	}
	if r.StartedAt != nil && r.StartedAt.Before(r.EventAt) {
		return errors.New("start before event")
	}
	if r.FinishedAt != nil && (r.FinishedAt.Before(r.EventAt) || r.StartedAt != nil && r.FinishedAt.Before(*r.StartedAt)) {
		return errors.New("finish before event or start")
	}
	switch r.Result {
	case Skipped:
		if r.StartedAt != nil || r.FinishedAt != nil || !r.Reason.isSkip() {
			return errors.New("invalid skip")
		}
		if r.Reason != OperatorSkip && r.Reason != SourceEmpty && r.Trigger != Timer {
			return errors.New("schedule-only skip")
		}
		return nil
	case Running, Success:
		if r.Reason != "" {
			return errors.New("unexpected reason")
		}
	case Failed, Interrupted:
		if !codeRE.MatchString(string(r.Reason)) || r.Reason.isSkip() {
			return errors.New("expected failure code")
		}
	default:
		return errors.New("invalid result")
	}
	if r.StartedAt == nil || (r.Result == Running) != (r.FinishedAt == nil) {
		return errors.New("inconsistent attempt times")
	}
	return nil
}
func (a ActiveRun) validate(mode Mode) error {
	if err := a.Run.validate(mode); err != nil {
		return err
	}
	if a.Result != Running {
		return errors.New("active attempt must be running")
	}
	switch a.Phase {
	case Checking, Copying:
	case Publishing, Rotating:
		if mode != Scheduled {
			return errors.New("manual job cannot publish generations")
		}
	default:
		return errors.New("invalid phase")
	}
	if mode == Manual {
		if a.Target != "" {
			return errors.New("manual job has a generation")
		}
		return nil
	}
	if a.Phase == Checking && a.Target == "" {
		return nil
	}
	if !generationRE.MatchString(a.Target) {
		return errors.New("invalid generation basename")
	}
	base := a.EventAt
	if a.Trigger == Timer {
		base = *a.ScheduledAt
	}
	if !strings.HasPrefix(a.Target, base.UTC().Format("2006-01-02_1504")) {
		return errors.New("generation does not match trigger time")
	}
	return nil
}
func equalTime(a, b *time.Time) bool {
	return a == nil && b == nil || a != nil && b != nil && a.Equal(*b)
}
func (j Job) validateHistory() error {
	if !utc(j.ScheduleSince) || !utc(j.LastSuccess) || !utc(j.LastScheduledAt) {
		return errors.New("expected UTC job timestamps")
	}
	if j.LastRuns == nil || len(j.LastRuns) > j.HistoryLimit() {
		return errors.New("invalid history array or length")
	}
	if pending := j.Recovery; pending != nil {
		if j.ActiveRun != nil || !j.Blocked {
			return errors.New("invalid recovery state")
		}
		if err := pending.validate(j.Mode); err != nil {
			return err
		}
	}
	a := j.ActiveRun
	if a != nil {
		if err := a.validate(j.Mode); err != nil {
			return fmt.Errorf("active_run: %w", err)
		}
	}
	seen := map[string]bool{}
	for i, r := range j.LastRuns {
		if err := r.validate(j.Mode); err != nil {
			return fmt.Errorf("last_runs[%d]: %w", i, err)
		}
		if seen[r.ID] || i > 0 && r.EventAt.After(j.LastRuns[i-1].EventAt) {
			return errors.New("duplicate or unordered attempts")
		}
		seen[r.ID] = true
		if a != nil && r.ID != a.ID && r.EventAt.After(a.EventAt) && (r.Result != Skipped || r.Reason != AlreadyRunning) {
			return errors.New("unexpected event during active attempt")
		}
		same := a != nil && a.ID == r.ID
		if same != (r.Result == Running) {
			return errors.New("history conflicts with active attempt")
		}
		if same && (r.Trigger != a.Trigger || !r.EventAt.Equal(a.EventAt) || !equalTime(r.StartedAt, a.StartedAt) || !equalTime(r.ScheduledAt, a.ScheduledAt)) {
			return errors.New("active attempt timestamps or trigger differ")
		}
	}
	if a != nil && !seen[a.ID] && (len(j.LastRuns) < j.HistoryLimit() || a.EventAt.After(j.LastRuns[len(j.LastRuns)-1].EventAt)) {
		return errors.New("active attempt missing within history window")
	}
	return nil
}
