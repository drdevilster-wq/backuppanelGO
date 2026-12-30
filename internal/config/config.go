// Package config defines the private job configuration. Validation is offline.
package config

import (
	"errors"
	"fmt"
	"math"
	"path"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/drdevilster-wq/backuppanelGO/internal/source"
	"github.com/drdevilster-wq/backuppanelGO/internal/target"
)

const Version = 1

type Config struct {
	Version   int    `json:"version"`
	NextJobID uint64 `json:"next_job_id"`
	Jobs      []Job  `json:"jobs"`
}

func New() Config { return Config{Version: Version, NextJobID: 1, Jobs: []Job{}} }

// AllocateID advances the persisted counter even if older jobs were deleted.
// Call under the store's write lock.
func (c *Config) AllocateID() (uint64, error) {
	id := c.NextJobID
	if id == 0 || id == math.MaxUint64 {
		return 0, errors.New("invalid or exhausted job ID sequence")
	}
	c.NextJobID++
	return id, nil
}

type Mode string

const (
	Manual    Mode = "manual"
	Scheduled Mode = "scheduled"
)

type Frequency string

const (
	Daily  Frequency = "daily"
	Weekly Frequency = "weekly"
)

type Schedule struct {
	Enabled bool       `json:"enabled"`
	Type    *Frequency `json:"type"`
	Weekday *string    `json:"weekday"`
	TimeUTC *string    `json:"time_utc"`
}
type Destination struct {
	Path string `json:"path"`
	UUID string `json:"uuid"`
}
type Job struct {
	ID              uint64        `json:"id"`
	Name            string        `json:"name"`
	Mode            Mode          `json:"mode"`
	Schedule        Schedule      `json:"schedule"`
	Source          source.Config `json:"source"`
	Destination     Destination   `json:"destination"`
	Blocked         bool          `json:"blocked"`
	ScheduleSince   *time.Time    `json:"schedule_since,omitempty"`
	LastScheduledAt *time.Time    `json:"last_scheduled_at"`
	Recovery        *ActiveRun    `json:"recovery,omitempty"`
	ActiveRun       *ActiveRun    `json:"active_run"`
	LastRuns        []Run         `json:"last_runs"`
	LastSuccess     *time.Time    `json:"last_success"`
}

func (j Job) HistoryLimit() int {
	if j.Mode == Scheduled {
		return 3
	}
	return 1
}

// A busy job still reaches the duplicate-run check to record its skip.
func (j Job) AutomaticEnabled() bool { return j.Mode == Scheduled && j.Schedule.Enabled && !j.Blocked }
func (c Config) Validate() error {
	if c.Version != Version {
		return fmt.Errorf("unsupported config version %d", c.Version)
	}
	if c.NextJobID == 0 || c.Jobs == nil {
		return errors.New("expected next_job_id and jobs array")
	}
	ids := map[uint64]bool{}
	paths := map[string]uint64{}
	folders := map[[2]string]uint64{}
	for _, j := range c.Jobs {
		if j.ID >= c.NextJobID || ids[j.ID] {
			return fmt.Errorf("invalid or duplicate job ID %d", j.ID)
		}
		ids[j.ID] = true
		if err := j.Validate(); err != nil {
			return fmt.Errorf("job %d: %w", j.ID, err)
		}
		// Destinations have fixed depth. Check for aliases of the same disk too.
		d := j.Destination
		key := [2]string{strings.ToLower(d.UUID), path.Base(d.Path)}
		if other := paths[d.Path]; other != 0 {
			return fmt.Errorf("jobs %d and %d share a destination path", other, j.ID)
		}
		if other := folders[key]; other != 0 {
			return fmt.Errorf("jobs %d and %d share a disk folder", other, j.ID)
		}
		paths[d.Path] = j.ID
		folders[key] = j.ID
	}
	return nil
}

var (
	nameRE = regexp.MustCompile(`^[\p{Latin}\p{Cyrillic}0-9 ._-]{1,64}$`)
	uuidRE = regexp.MustCompile(`(?i)^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
)

func (j Job) Validate() error {
	if j.ID == 0 {
		return errors.New("missing job ID")
	}
	if !nameRE.MatchString(j.Name) || strings.TrimSpace(j.Name) == "" {
		return errors.New("invalid job name")
	}
	if err := j.validateSchedule(); err != nil {
		return err
	}
	p, err := source.New(j.Source)
	if err != nil {
		return err
	}
	if err = p.Validate(); err != nil {
		return err
	}
	d := j.Destination
	if !utf8.ValidString(d.Path) || !target.IsStrictPath(d.Path) || !strings.HasPrefix(d.Path, "/mnt/") || strings.Count(d.Path, "/") != 3 {
		return errors.New("expected /mnt/<disk>/<folder>")
	}
	if !uuidRE.MatchString(d.UUID) || d.UUID == "00000000-0000-0000-0000-000000000000" {
		return errors.New("invalid filesystem UUID")
	}
	return j.validateHistory()
}
func (j Job) validateSchedule() error {
	s := j.Schedule
	switch j.Mode {
	case Manual:
		if s.Enabled || s.Type != nil || s.Weekday != nil || s.TimeUTC != nil || j.LastScheduledAt != nil || j.ScheduleSince != nil {
			return errors.New("manual job has scheduling data")
		}
		return nil
	case Scheduled:
	default:
		return errors.New("invalid job mode")
	}
	if s.Type == nil || s.TimeUTC == nil {
		return errors.New("missing schedule type or time")
	}
	if _, err := time.Parse("15:04", *s.TimeUTC); err != nil || len(*s.TimeUTC) != 5 {
		return errors.New("expected UTC time HH:MM")
	}
	switch *s.Type {
	case Daily:
		if s.Weekday != nil {
			return errors.New("daily schedule has a weekday")
		}
	case Weekly:
		if s.Weekday != nil {
			switch *s.Weekday {
			case "monday", "tuesday", "wednesday", "thursday", "friday", "saturday", "sunday":
				return nil
			}
		}
		return errors.New("invalid weekly weekday")
	default:
		return errors.New("invalid schedule type")
	}
	return nil
}
