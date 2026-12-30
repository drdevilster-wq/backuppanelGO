package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/drdevilster-wq/backuppanelGO/internal/config"
	"github.com/drdevilster-wq/backuppanelGO/internal/source"
	"github.com/drdevilster-wq/backuppanelGO/internal/target"
)

type memory struct {
	mu   sync.Mutex
	c    config.Config
	fail error
}

func (m *memory) Snapshot() (config.Config, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	b, e := json.Marshal(m.c)
	if e != nil {
		return config.Config{}, e
	}
	var c config.Config
	e = json.Unmarshal(b, &c)
	return c, e
}
func (m *memory) Update(fn func(*config.Config) error) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.fail != nil && !errors.Is(m.fail, config.ErrPublished) {
		return m.fail
	}
	if err := fn(&m.c); err != nil {
		return err
	}
	return m.fail
}
func example() Draft {
	return Draft{Name: "Тест", Mode: config.Manual, Source: source.Config{Protocol: source.SMB, Host: "192.0.2.1", SMB: &source.SMBOptions{Share: "archive", Login: "alice", Password: "hidden-marker"}}, Destination: config.Destination{Path: "/mnt/test/git", UUID: "abcdef00-1234-5678-abcd-000000000001"}}
}
func scheduled(d Draft) Draft {
	freq := config.Daily
	clock := "07:00"
	d.Mode = config.Scheduled
	d.Schedule = config.Schedule{Enabled: true, Type: &freq, TimeUTC: &clock}
	return d
}
func fixture() (*Service, *memory) {
	m := &memory{c: config.New()}
	s := &Service{store: m,
		checkSource: func(context.Context, source.Config) (source.Result, error) {
			return source.Result{Status: source.OK, Empty: true}, nil
		},
		checkTarget: func(context.Context, target.Request) (target.Report, error) { return target.Report{Safe: true}, nil },
		prepare: func(_ context.Context, r target.PrepareRequest) (target.PrepareResult, error) {
			if r.Mode == target.ModeSelectExisting {
				if !r.ConfirmMirrorRisk {
					return target.PrepareResult{Status: target.StatusConfirmation}, nil
				}
				return target.PrepareResult{Status: target.StatusSelected}, nil
			}
			return target.PrepareResult{Status: target.StatusCreated, Created: true}, nil
		}}
	return s, m
}
func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
func TestCRUD(t *testing.T) {
	ctx := context.Background()
	s, m := fixture()
	d := example()
	d.SelectExisting = true
	if _, e := s.Create(ctx, d); !errors.Is(e, ErrConfirm) || len(m.c.Jobs) != 0 {
		t.Fatal(e)
	}
	d.ConfirmMirrorRisk = true
	out, e := s.Create(ctx, d)
	must(t, e)
	if out.ID != 1 || !out.Published || !out.Source.Empty {
		t.Fatal(out)
	}
	d, r, e := s.Edit(1)
	must(t, e)
	if d.Source.SMB.Password != "" {
		t.Fatal("password returned")
	}
	if _, e = s.Update(ctx, r, d); !errors.Is(e, ErrUnchanged) {
		t.Fatal(e)
	}
	d.Source.Host = "192.0.2.2"
	if _, e = s.Update(ctx, r, d); e == nil {
		t.Fatal("reused password across hosts")
	}
	d.Source.Host = "192.0.2.1"
	d.Name = "edited"
	m.c.Jobs[0].Blocked = true
	if _, e = s.Update(ctx, r, d); !errors.Is(e, ErrStale) {
		t.Fatal(e)
	}
	_, r, e = s.Edit(1)
	must(t, e)
	s.prepare = func(context.Context, target.PrepareRequest) (target.PrepareResult, error) {
		t.Fatal("unexpected write probe")
		return target.PrepareResult{}, nil
	}
	_, e = s.Update(ctx, r, d)
	must(t, e)
	if !m.c.Jobs[0].Blocked || m.c.Jobs[0].Source.SMB.Password != "hidden-marker" {
		t.Fatal("state lost")
	}
	b, e := s.ExportSettings()
	must(t, e)
	if strings.Contains(string(b), "password") || strings.Contains(string(b), "hidden-marker") {
		t.Fatal("secret exported")
	}
	if !errors.Is(s.Delete(ctx, r, true), ErrStale) {
		t.Fatal("stale delete")
	}
	_, r, e = s.Edit(1)
	must(t, e)
	if !errors.Is(s.Delete(ctx, r, false), ErrConfirm) {
		t.Fatal("deleted without confirmation")
	}
	m.c.Jobs[0].ActiveRun = &config.ActiveRun{}
	if !errors.Is(s.Delete(ctx, r, true), ErrActive) {
		t.Fatal("active delete")
	}
	if _, e = s.Update(ctx, r, d); !errors.Is(e, ErrActive) {
		t.Fatal("active edit")
	}
	m.c.Jobs[0].ActiveRun = nil
	must(t, s.Delete(ctx, r, true))
	if len(m.c.Jobs) != 0 || m.c.NextJobID != 2 {
		t.Fatal("incorrect deletion")
	}
}
func TestTransitions(t *testing.T) {
	ctx := context.Background()
	s, m := fixture()
	_, e := s.Create(ctx, example())
	must(t, e)
	d, r, e := s.Edit(1)
	must(t, e)
	d = scheduled(d)
	if _, e = s.Update(ctx, r, d); !errors.Is(e, ErrTransition) {
		t.Fatal(e)
	}
	d.Destination.Path += "-daily"
	d.SelectExisting = true
	if _, e = s.Update(ctx, r, d); !errors.Is(e, ErrTransition) {
		t.Fatal(e)
	}
	d.SelectExisting = false
	s.prepare = func(_ context.Context, req target.PrepareRequest) (target.PrepareResult, error) {
		if req.Mode != target.ModeScheduledNew {
			t.Fatal(req.Mode)
		}
		return target.PrepareResult{Status: target.StatusCreated, Created: true}, nil
	}
	a, e := s.Update(ctx, r, d)
	must(t, e)
	if a.ID != 1 || len(m.c.Jobs) != 1 {
		t.Fatal(a)
	}
	d, r, e = s.Edit(1)
	must(t, e)
	*d.Schedule.TimeUTC = "11:00"
	_, e = s.Update(ctx, r, d)
	must(t, e)
	_, r, e = s.Edit(1)
	must(t, e)
	if _, e = s.Update(ctx, r, example()); !errors.Is(e, ErrTransition) {
		t.Fatal(e)
	}
}
func TestLateFailure(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s, m := fixture()
	m.fail = config.ErrConflict
	out, e := s.Create(ctx, example())
	var left *target.LeftBehindError
	if !errors.As(e, &left) || !errors.Is(e, config.ErrConflict) || left.Path != "/mnt/test/git" || out.Published {
		t.Fatal(out, e)
	}
	m.fail = nil
	cancel()
	if _, e = s.Create(ctx, example()); !errors.Is(e, context.Canceled) {
		t.Fatal(e)
	}
	if len(m.c.Jobs) > 0 {
		t.Fatal("saved after failure")
	}
}
func TestRace(t *testing.T) {
	ctx := context.Background()
	s, m := fixture()
	ch := make(chan error, 2)
	for i := 0; i < 2; i++ {
		go func() { _, e := s.Create(ctx, example()); ch <- e }()
	}
	a, b := <-ch, <-ch
	if (a == nil) == (b == nil) || len(m.c.Jobs) != 1 {
		t.Fatal("duplicate target")
	}
	d, r, e := s.Edit(1)
	must(t, e)
	d.Name = "updated"
	s.checkSource = func(context.Context, source.Config) (source.Result, error) {
		m.c.Jobs[0].ActiveRun = &config.ActiveRun{}
		return source.Result{Status: source.OK}, nil
	}
	if _, e = s.Update(ctx, r, d); !errors.Is(e, ErrActive) {
		t.Fatal(e)
	}
}

func TestSourceFailureAndSSHExport(t *testing.T) {
	ctx := context.Background()
	s, m := fixture()
	d := example()
	d.Source = source.Config{Protocol: source.SSH, Host: "192.0.2.1", Path: "/srv/backup", SSH: &source.SSHOptions{Login: "alice", Password: "private-marker"}}
	check := s.checkSource
	s.checkSource = func(context.Context, source.Config) (source.Result, error) {
		return source.Result{Status: source.ChangedKey}, nil
	}
	out, e := s.Create(ctx, d)
	if !errors.Is(e, ErrSource) || out.Source.Status != source.ChangedKey || out.Target.Created || len(m.c.Jobs) != 0 {
		t.Fatal(out, e)
	}
	s.checkSource = check
	_, e = s.Create(ctx, d)
	must(t, e)
	view, e := s.List()
	must(t, e)
	if len(view) != 1 || view[0].Source.SSH.Login != "alice" {
		t.Fatal(view)
	}
	data, e := s.ExportSettings()
	must(t, e)
	if strings.Contains(string(data), "private-marker") || strings.Contains(string(data), "password") {
		t.Fatal("SSH credential exported")
	}
	draft, r, e := s.Edit(1)
	must(t, e)
	draft.Source.SSH.Port = 2222
	if _, e = s.Update(ctx, r, draft); e == nil {
		t.Fatal("password reused after port change")
	}
	s.checkSource = func(context.Context, source.Config) (source.Result, error) {
		return source.Result{}, context.DeadlineExceeded
	}
	_, report, e := s.CheckSaved(ctx, 1)
	if !report.Safe || !errors.Is(e, context.DeadlineExceeded) {
		t.Fatal("did not check both endpoints")
	}
	must(t, s.Delete(ctx, r, true))
	if _, e = s.Preview(ctx, r, d.Source, nil); !errors.Is(e, ErrMissing) {
		t.Fatal("deleted revision still accepted")
	}
}

func TestPublishedWarning(t *testing.T) {
	s, m := fixture()
	m.fail = config.ErrPublished
	out, e := s.Create(context.Background(), example())
	var left *target.LeftBehindError
	if out.ID != 1 || !out.Published || !errors.Is(e, config.ErrPublished) || errors.As(e, &left) {
		t.Fatal(out, e)
	}
}

func TestListStatusAndPrivateExport(t *testing.T) {
	s, m := fixture()
	_, err := s.Create(context.Background(), scheduled(example()))
	must(t, err)
	j := &m.c.Jobs[0]
	at := time.Date(2026, 2, 22, 2, 59, 0, 0, time.UTC)
	later := at.Add(time.Minute)
	prev := at.Add(-24 * time.Hour)
	j.LastSuccess = &prev
	run := config.Run{ID: "private-attempt", Trigger: config.Play, EventAt: at, StartedAt: &at, Result: config.Running}
	j.ActiveRun = &config.ActiveRun{Run: run, Phase: config.Copying, Target: "2026-02-22_0259"}
	j.LastRuns = []config.Run{
		{ID: "skip", Trigger: config.Timer, EventAt: later, ScheduledAt: &later, Result: config.Skipped, Reason: config.AlreadyRunning},
		run,
	}
	must(t, m.c.Validate())
	list, err := s.List()
	must(t, err)
	status := list[0].Status
	if !list[0].Active || status.Phase != config.Copying || !status.LastSuccess.Equal(prev) || len(status.History) != 2 || status.History[0].Reason != config.AlreadyRunning {
		t.Fatal(status)
	}
	data, err := json.Marshal(list)
	must(t, err)
	export, err := s.ExportSettings()
	must(t, err)
	for _, secret := range []string{"private-attempt", "hidden-marker", "password", "2026-02-22_0259"} {
		if strings.Contains(string(data), secret) || strings.Contains(string(export), secret) {
			t.Fatal("unexpected private field", secret)
		}
	}
	if strings.Contains(string(export), "status") || !strings.Contains(string(data), "already_running") {
		t.Fatal("incorrect history projection")
	}
}
