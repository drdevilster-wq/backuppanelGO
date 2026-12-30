package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path"
	"strings"
	"time"

	"github.com/drdevilster-wq/backuppanelGO/internal/config"
	"github.com/drdevilster-wq/backuppanelGO/internal/source"
	"github.com/drdevilster-wq/backuppanelGO/internal/target"
)

// PublicSource is an allow-list. Private source.Config is never embedded
// in the output, including future protocol fields.
type PublicSource struct {
	Protocol source.Protocol `json:"protocol"`
	Host     string          `json:"host"`
	Path     string          `json:"path"`
	SSH      *PublicSSH      `json:"ssh,omitempty"`
	SMB      *PublicSMB      `json:"smb,omitempty"`
}
type PublicSSH struct {
	Port  int    `json:"port"`
	Login string `json:"login"`
}
type PublicSMB struct {
	Share string `json:"share"`
	Login string `json:"login"`
}

// Attempt contains only the fields needed for the history dialog.
type Attempt struct {
	Trigger     config.Trigger `json:"trigger"`
	ScheduledAt *time.Time     `json:"scheduled_at"`
	StartedAt   *time.Time     `json:"started_at"`
	FinishedAt  *time.Time     `json:"finished_at"`
	Result      config.Outcome `json:"result"`
	Reason      config.Reason  `json:"reason"`
}

type Status struct {
	Recovery    bool         `json:"recovery,omitempty"`
	Phase       config.Phase `json:"phase,omitempty"`
	LastSuccess *time.Time   `json:"last_success"`
	History     []Attempt    `json:"history"`
}

type View struct {
	Status      *Status            `json:"status,omitempty"`
	Active      bool               `json:"-"`
	ID          uint64             `json:"id"`
	Name        string             `json:"name"`
	Mode        config.Mode        `json:"mode"`
	Schedule    config.Schedule    `json:"schedule"`
	Source      PublicSource       `json:"source"`
	Destination config.Destination `json:"destination"`
	Blocked     bool               `json:"blocked"`
}

// Public returns the credential-free fields for the list and editor.
func Public(src source.Config) PublicSource {
	p := PublicSource{Protocol: src.Protocol, Host: src.Host, Path: src.Path}
	if a := src.SSH; a != nil {
		p.SSH = &PublicSSH{a.Port, a.Login}
	}
	if a := src.SMB; a != nil {
		p.SMB = &PublicSMB{a.Share, a.Login}
	}
	return p
}

func views(c config.Config) []View {
	list := make([]View, 0, len(c.Jobs))
	for _, j := range c.Jobs {
		p := Public(j.Source)
		list = append(list, View{Active: j.ActiveRun != nil, ID: j.ID, Name: j.Name, Mode: j.Mode, Schedule: j.Schedule, Source: p, Destination: j.Destination, Blocked: j.Blocked})
	}
	return list
}
func (s *Service) List() ([]View, error) {
	c, e := s.store.Snapshot()
	if e != nil {
		return nil, e
	}
	// Enrich only the list. The recovery export must not include attempts.
	list := views(c)
	for i, j := range c.Jobs {
		status := &Status{Recovery: j.Recovery != nil, LastSuccess: j.LastSuccess, History: make([]Attempt, 0, len(j.LastRuns))}
		if j.ActiveRun != nil {
			status.Phase = j.ActiveRun.Phase
		} else if op, _ := s.reservations.Load(j.ID); op == "compare" {
			status.Phase = "comparing"
			list[i].Active = true
		}
		for _, r := range j.LastRuns {
			status.History = append(status.History, Attempt{r.Trigger, r.ScheduledAt, r.StartedAt, r.FinishedAt, r.Result, r.Reason})
		}
		list[i].Status = status
	}
	return list, nil
}

// ExportSettings returns a recovery template. It contains neither passwords
// nor live attempts. Restoring it requires credentials and destination checks.
func (s *Service) ExportSettings() ([]byte, error) {
	c, e := s.store.Snapshot()
	if e != nil {
		return nil, e
	}
	return json.MarshalIndent(struct {
		Version   int    `json:"version"`
		NextJobID uint64 `json:"next_job_id"`
		Jobs      []View `json:"jobs"`
	}{c.Version, c.NextJobID, views(c)}, "", "  ")
}

// Preview permits explicit SSH trust only here. Saving always checks again.
func (s *Service) Preview(ctx context.Context, r Revision, src source.Config, consent *source.SSHConfirmation) (source.Result, error) {
	if r.job.ID != 0 {
		c, e := s.store.Snapshot()
		if e != nil {
			return source.Result{}, e
		}
		if _, e = r.current(c); e != nil {
			return source.Result{}, e
		}
		src = resolve(src, r.job.Source)
	}
	p, e := source.New(src)
	if e != nil {
		return source.Result{}, e
	}
	if consent == nil {
		return p.Preview(ctx)
	}
	ssh, ok := p.(source.SSHProvider)
	if !ok {
		return source.Result{}, errors.New("SSH consent for non-SSH source")
	}
	return ssh.PreviewConfirmed(ctx, *consent)
}

// CheckSaved checks both endpoints on open or after cancellation. A failed
// check does not prevent leaving the form or deleting a saved job.
func (s *Service) CheckSaved(ctx context.Context, id uint64) (source.Result, target.Report, error) {
	c, e := s.store.Snapshot()
	if e != nil {
		return source.Result{}, target.Report{}, e
	}
	i, e := find(c, id)
	if e != nil {
		return source.Result{}, target.Report{}, e
	}
	j := c.Jobs[i]
	a, ea := s.checkSource(ctx, j.Source)
	b, eb := s.checkTarget(ctx, request(c, j))
	return a, b, errors.Join(ea, eb)
}

// CheckDestination previews a path without creating a directory or probing writes.
func (s *Service) CheckDestination(ctx context.Context, r Revision, d config.Destination, mode config.Mode, existing bool) (target.Report, error) {
	c, err := s.store.Snapshot()
	if err != nil {
		return target.Report{}, err
	}
	old := r.job
	if old.ID != 0 {
		if _, err = r.current(c); err != nil {
			return target.Report{}, err
		}
		if old.Mode == config.Scheduled && mode != old.Mode || mode == config.Scheduled && old.Destination.Path == d.Path && (old.Mode != mode || old.Destination.UUID != d.UUID) {
			return target.Report{}, ErrTransition
		}
	}
	if mode != config.Manual && mode != config.Scheduled || mode == config.Scheduled && existing {
		return target.Report{}, ErrTransition
	}
	for _, j := range c.Jobs {
		if j.ID != old.ID && strings.EqualFold(j.Destination.UUID, d.UUID) && path.Base(j.Destination.Path) == path.Base(d.Path) {
			return target.Report{Reasons: []string{"Каталог уже занят другим заданием."}}, nil
		}
	}
	req := request(c, config.Job{ID: old.ID, Destination: d})
	if old.ID != 0 && old.Destination == d {
		return s.checkTarget(ctx, req)
	}
	report, err := target.Check(ctx, req)
	if err != nil || !report.Safe {
		return report, err
	}
	info, err := os.Lstat(d.Path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return target.Report{}, err
	}
	if existing && (err != nil || !info.IsDir()) {
		return target.Report{Reasons: []string{"Выберите существующий каталог."}}, nil
	}
	if !existing && err == nil {
		return target.Report{Reasons: []string{"Папка уже существует. Укажите новое имя."}}, nil
	}
	return report, nil
}
