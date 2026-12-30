// Package jobs applies validated form changes to the private config store.
package jobs

import (
	"context"
	"errors"
	"fmt"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync"

	"github.com/drdevilster-wq/backuppanelGO/internal/config"
	"github.com/drdevilster-wq/backuppanelGO/internal/source"
	"github.com/drdevilster-wq/backuppanelGO/internal/target"
	"github.com/drdevilster-wq/backuppanelGO/internal/transfer"
)

var (
	ErrMissing    = errors.New("job not found")
	ErrActive     = errors.New("job is running")
	ErrStale      = errors.New("job changed; reopen the editor")
	ErrUnchanged  = errors.New("no changes")
	ErrTransition = errors.New("invalid job mode or destination transition")
	ErrConfirm    = errors.New("confirmation required")
	ErrSource     = errors.New("source check failed")
	ErrTarget     = errors.New("destination check failed")
)

// Draft contains only editable settings. Discarding it has no side effects.
type Draft struct {
	Name              string
	Mode              config.Mode
	Schedule          config.Schedule
	Source            source.Config
	Destination       config.Destination
	SelectExisting    bool
	ConfirmMirrorRisk bool
	ConfirmDiskChange bool
}

// Revision is an opaque server-side snapshot, never supplied by a client.
type Revision struct {
	job  config.Job
	play *playAdmission
}

func (Revision) String() string   { return "[revision]" }
func (Revision) GoString() string { return "[revision]" }

type Result struct {
	ID        uint64
	Published bool
	Source    source.Result
	Target    target.PrepareResult
}

type repository interface {
	Snapshot() (config.Config, error)
	Update(func(*config.Config) error) error
}
type Service struct {
	engine       transfer.Engine
	store        repository
	writes       sync.Mutex
	measurements sync.Map
	reservations sync.Map
	checkSource  func(context.Context, source.Config) (source.Result, error)
	checkTarget  func(context.Context, target.Request) (target.Report, error)
	prepare      func(context.Context, target.PrepareRequest) (target.PrepareResult, error)
}

func New(store *config.Store) *Service {
	return &Service{store: store, prepare: target.Prepare, checkTarget: checkExisting,
		checkSource: func(ctx context.Context, c source.Config) (source.Result, error) {
			p, err := source.New(c)
			if err != nil {
				return source.Result{}, err
			}
			return p.Check(ctx)
		}}
}
func checkExisting(ctx context.Context, req target.Request) (target.Report, error) {
	report, err := target.Check(ctx, req)
	if err != nil || !report.Safe {
		return report, err
	}
	// Check also accepts a missing directory for creation. Edits must not.
	info, err := os.Lstat(req.Path)
	if err != nil {
		return target.Report{}, err
	}
	if !info.IsDir() {
		return target.Report{}, ErrTarget
	}
	return report, nil
}
func find(c config.Config, id uint64) (int, error) {
	for i, j := range c.Jobs {
		if j.ID == id {
			return i, nil
		}
	}
	return -1, ErrMissing
}
func (r Revision) current(c config.Config) (int, error) {
	i, err := find(c, r.job.ID)
	if err != nil {
		return -1, err
	}
	if c.Jobs[i].ActiveRun != nil {
		return -1, ErrActive
	}
	if c.Jobs[i].Recovery != nil {
		return -1, ErrBlocked
	}
	if r.play != nil && activeBackups(c) != r.play.running {
		return -1, ErrStale
	}
	if !reflect.DeepEqual(c.Jobs[i], r.job) {
		return -1, ErrStale
	}
	return i, nil
}

// Edit returns a detached draft. Existing credentials stay on the server.
func (s *Service) Edit(id uint64) (Draft, Revision, error) {
	c, err := s.store.Snapshot()
	if err != nil {
		return Draft{}, Revision{}, err
	}
	i, err := find(c, id)
	if err != nil {
		return Draft{}, Revision{}, err
	}
	j := c.Jobs[i]

	if j.ActiveRun != nil {
		return Draft{}, Revision{}, ErrActive
	}
	d := Draft{Name: j.Name, Mode: j.Mode, Schedule: j.Schedule, Source: j.Source, Destination: j.Destination}
	d.Schedule.Type = clone(j.Schedule.Type)
	d.Schedule.Weekday = clone(j.Schedule.Weekday)
	d.Schedule.TimeUTC = clone(j.Schedule.TimeUTC)
	if j.Source.SSH != nil {
		d.Source.SSH = clone(j.Source.SSH)
		d.Source.SSH.Password = ""
	}
	if j.Source.SMB != nil {
		d.Source.SMB = clone(j.Source.SMB)
		d.Source.SMB.Password = ""
	}
	return d, Revision{job: j}, nil
}
func clone[T any](p *T) *T {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func resolve(c, old source.Config) source.Config {
	if c.Host != old.Host || c.Protocol != old.Protocol {
		return c
	}
	if a, b := c.SSH, old.SSH; a != nil && b != nil && a.Port == b.Port && a.Login == b.Login && a.Password == "" {
		c.SSH = clone(a)
		c.SSH.Password = b.Password
	}
	if a, b := c.SMB, old.SMB; a != nil && b != nil && a.Login == b.Login && a.Password == "" {
		c.SMB = clone(a)
		c.SMB.Password = b.Password
	}
	return c
}

func (s *Service) Create(ctx context.Context, d Draft) (Result, error) {
	return s.save(ctx, Revision{}, d)
}
func (s *Service) Update(ctx context.Context, r Revision, d Draft) (Result, error) {
	if r.job.ID == 0 {
		return Result{}, ErrMissing
	}
	return s.save(ctx, r, d)
}
func (s *Service) Delete(ctx context.Context, r Revision, confirmed bool) error {
	if !confirmed {
		return ErrConfirm
	}
	s.writes.Lock()
	defer s.writes.Unlock()
	if _, busy := s.reservations.Load(r.job.ID); busy {
		return ErrActive
	}
	return s.store.Update(func(c *config.Config) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		i, err := r.current(*c)
		if err != nil {
			return err
		}
		c.Jobs = slices.Delete(c.Jobs, i, i+1)
		return nil
	})
}

func build(c *config.Config, r Revision, d Draft) (config.Job, error) {
	old := r.job
	j := old
	i := -1
	var err error
	if old.ID == 0 {
		j.ID, err = c.AllocateID()
		j.LastRuns = []config.Run{}
	} else {
		i, err = r.current(*c)
	}
	if err != nil {
		return config.Job{}, err
	}
	j.Name, j.Mode, j.Schedule, j.Destination = d.Name, d.Mode, d.Schedule, d.Destination
	j.Source = resolve(d.Source, old.Source)
	if i >= 0 {
		if reflect.DeepEqual(j, old) {
			return j, ErrUnchanged
		}
		if j.Mode != old.Mode {
			if old.Mode != config.Manual || j.Mode != config.Scheduled || j.Destination.Path == old.Destination.Path || !reflect.DeepEqual(j.Source, old.Source) {
				return j, ErrTransition
			}
		}
		if old.Destination.Path == j.Destination.Path && old.Destination.UUID != j.Destination.UUID {
			if j.Mode == config.Scheduled {
				return j, ErrTransition
			}
			if !d.ConfirmDiskChange {
				return j, ErrConfirm
			}
		}
	}
	if i >= 0 && j.Destination != old.Destination && diskBlock(old) {
		j.Blocked = false
	}
	if j.AutomaticEnabled() && (!old.AutomaticEnabled() || !reflect.DeepEqual(old.Schedule, j.Schedule)) {
		activateSchedule(&j)
	}
	if i >= 0 && j.Mode == config.Scheduled && j.Destination != old.Destination {
		// A new empty root cannot inherit the publication state of the old one.
		j.LastSuccess = nil
	}
	if j.Mode == config.Scheduled && d.SelectExisting {
		return j, ErrTransition
	}
	if i < 0 {
		c.Jobs = append(c.Jobs, j)
	} else {
		c.Jobs[i] = j
	}
	return j, c.Validate()
}

func request(c config.Config, j config.Job) target.Request {
	req := target.Request{Path: j.Destination.Path, UUID: j.Destination.UUID}
	for _, other := range c.Jobs {
		if other.ID != j.ID {
			req.OtherJobs = append(req.OtherJobs, other.Destination.Path)
		}
	}
	return req
}

func (s *Service) save(ctx context.Context, r Revision, d Draft) (out Result, err error) {
	if err = ctx.Err(); err != nil {
		return
	}
	c, err := s.store.Snapshot()
	if err != nil {
		return
	}
	j, err := build(&c, r, d)
	if err != nil {
		return
	}
	out.Source, err = s.checkSource(ctx, j.Source)
	if err != nil {
		return
	}
	if !out.Source.OK() {
		return out, ErrSource
	}

	// Serialize destination changes, never holding the config lock across I/O.
	s.writes.Lock()
	defer s.writes.Unlock()
	if _, busy := s.reservations.Load(r.job.ID); busy {
		return out, ErrActive
	}
	if err = ctx.Err(); err != nil {
		return
	}
	c, err = s.store.Snapshot()
	if err != nil {
		return
	}
	j, err = build(&c, r, d)
	if err != nil {
		return
	}
	req := request(c, j)
	if r.job.Destination == j.Destination {
		report, e := s.checkTarget(ctx, req)
		if e != nil {
			return out, e
		}
		if !report.Safe {
			return out, fmt.Errorf("%w: %s", ErrTarget, strings.Join(report.Reasons, ", "))
		}
	} else {
		mode := target.ModeCreateNew
		if j.Mode == config.Scheduled {
			mode = target.ModeScheduledNew
		} else if d.SelectExisting {
			mode = target.ModeSelectExisting
		}
		out.Target, err = s.prepare(ctx, target.PrepareRequest{Request: req, Mode: mode, ConfirmMirrorRisk: d.ConfirmMirrorRisk})
		if err != nil {
			return
		}
		switch out.Target.Status {
		case target.StatusCreated, target.StatusSelected:
		case target.StatusConfirmation:
			return out, ErrConfirm
		default:
			err = fmt.Errorf("%w: %s", ErrTarget, strings.Join(out.Target.Reasons, ", "))
		}
	}
	var id uint64
	if err == nil {
		err = s.store.Update(func(latest *config.Config) error {
			if e := ctx.Err(); e != nil {
				return e
			}
			saved, e := build(latest, r, d)
			id = saved.ID
			return e
		})
	}
	if err == nil || errors.Is(err, config.ErrPublished) {
		out.Published = true
		out.ID = id
	} else if out.Target.Created {
		err = &target.LeftBehindError{Path: req.Path, Err: err}
	}
	return
}
