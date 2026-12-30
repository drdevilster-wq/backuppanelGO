package config

import (
	"encoding/json"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/drdevilster-wq/backuppanelGO/internal/source"
)

func ptr[T any](v T) *T { return &v }
func job() Job {
	return Job{ID: 1, Name: "Бэкап Git_1.2-3", Mode: Manual,
		Source:      source.Config{Protocol: source.SSH, Host: "192.0.2.1", Path: "/srv/backup", SSH: &source.SSHOptions{Login: "alice", Password: "example"}},
		Destination: Destination{"/mnt/test/git", "abcdef00-1234-5678-abcd-000000000001"}, LastRuns: []Run{}}
}
func weekly() Job {
	j := job()
	j.Mode = Scheduled
	j.Source = source.Config{Protocol: source.SMB, Host: "192.0.2.2", SMB: &source.SMBOptions{Share: "archive", Login: "alice", Password: "example"}}
	j.Schedule = Schedule{true, ptr(Weekly), ptr("friday"), ptr("17:00")}
	return j
}
func valid(t *testing.T, j Job, want bool) {
	t.Helper()
	err := j.Validate()
	if (err == nil) != want {
		t.Fatalf("expected valid=%v, got %v", want, err)
	}
}
func TestIDsAndDestinations(t *testing.T) {
	c := New()
	if e := c.Validate(); e != nil {
		t.Fatal(e)
	}
	a, b := job(), weekly()
	a.ID, _ = c.AllocateID()
	b.ID, _ = c.AllocateID()
	b.Destination.Path += "-old"
	c.Jobs = []Job{a, b}
	if e := c.Validate(); e != nil {
		t.Fatal(e)
	}
	raw, e := json.Marshal(c)
	if e != nil {
		t.Fatal(e)
	}
	for _, x := range []string{"block_reason", "blocking_policy", "generations", "settings"} {
		if strings.Contains(string(raw), x) {
			t.Fatal(x)
		}
	}
	if !strings.Contains(string(raw), `"type":null,"weekday":null,"time_utc":null`) {
		t.Fatal("manual schedule")
	}
	var loaded Config
	if e = json.Unmarshal(raw, &loaded); e != nil || loaded.Validate() != nil {
		t.Fatal("round trip", e)
	}
	c.Jobs = c.Jobs[:1]
	if id, e := c.AllocateID(); id != 3 || e != nil {
		t.Fatal(id, e)
	}
	c.NextJobID = math.MaxUint64
	if _, e := c.AllocateID(); e == nil {
		t.Fatal("ID wrapped")
	}
	for _, change := range []func(*Config){
		func(c *Config) { c.Version++ }, func(c *Config) { c.NextJobID = 2 }, func(c *Config) { c.Jobs = nil }, func(c *Config) { c.Jobs[1].ID = 1 },
		func(c *Config) { c.Jobs[1].Destination.Path = "/mnt/test/git" },
		func(c *Config) {
			c.Jobs[1].Destination = Destination{"/mnt/other/git", strings.ToUpper(a.Destination.UUID)}
		},
	} {
		x := loaded
		x.Jobs = append([]Job{}, loaded.Jobs...)
		change(&x)
		if x.Validate() == nil {
			t.Fatal("invalid configuration accepted")
		}
	}
}
func TestFields(t *testing.T) {
	j := job()
	j.Name = strings.Repeat("я", 64)
	valid(t, j, true)
	for _, n := range []string{"", "  ", "user/name", "x\ny", j.Name + "a"} {
		x := j
		x.Name = n
		valid(t, x, false)
	}
	for _, p := range []string{"/mnt/d", "/mnt/d/a/b", "/mnt/d/..", "/mnt//a", "/home/d/a"} {
		x := j
		x.Destination.Path = p
		valid(t, x, false)
	}
	j = weekly()
	j.Schedule.Enabled = false
	valid(t, j, true)
	if j.AutomaticEnabled() {
		t.Fatal("disabled")
	}
	j.Schedule.Type = ptr(Daily)
	valid(t, j, false)
	j.Schedule.Weekday = nil
	valid(t, j, true)
	for _, v := range []string{"7:01", "24:00", "00:60", "12:00:00"} {
		j.Schedule.TimeUTC = ptr(v)
		valid(t, j, false)
	}
	for _, change := range []func(*Job){
		func(j *Job) { j.Destination.UUID = "wrong" }, func(j *Job) { j.Source.Path = "../x" }, func(j *Job) { j.Source.SMB = nil },
		func(j *Job) { j.Mode = Manual }, func(j *Job) { j.Schedule.Weekday = ptr("someday") }, func(j *Job) { j.LastSuccess = ptr(time.Now().In(time.FixedZone("test", 3600))) },
	} {
		x := weekly()
		change(&x)
		valid(t, x, false)
	}
}
func TestHistory(t *testing.T) {
	at := time.Date(2026, 12, 25, 17, 0, 0, 0, time.UTC)
	r := Run{ID: "r1", Trigger: Timer, EventAt: at, ScheduledAt: &at, StartedAt: ptr(at.Add(time.Minute)), Result: Running}
	j := weekly()
	j.ActiveRun = &ActiveRun{Run: r, Phase: Copying, Target: "2026-12-25_1700_01"}
	j.LastRuns = []Run{r}
	valid(t, j, true)
	j.ActiveRun.Target = "../bad"
	valid(t, j, false)
	j.ActiveRun.Target = "2026-12-25_1700"
	j.LastRuns[0].ID = "other"
	valid(t, j, false)
	j.LastRuns[0] = r
	for i, id := range []string{"a", "b", "c"} {
		t2 := at.Add(time.Duration(i+1) * time.Hour)
		skip := Run{ID: id, Trigger: Timer, EventAt: t2, ScheduledAt: &t2, Result: Skipped, Reason: AlreadyRunning}
		j.LastRuns = append([]Run{skip}, j.LastRuns...)
		if i == 2 {
			valid(t, j, false)
			j.LastRuns = j.LastRuns[:3]
		}
		valid(t, j, true)
	}
	j.LastRuns[0], j.LastRuns[1] = j.LastRuns[1], j.LastRuns[0]
	valid(t, j, false)
	j = job()
	r.Trigger = Play
	r.ScheduledAt = nil
	r.Result = Failed
	r.Reason = "source_unreachable"
	r.FinishedAt = ptr(at.Add(time.Hour))
	j.LastRuns = []Run{r}
	valid(t, j, true)
	j.LastRuns = append(j.LastRuns, r)
	valid(t, j, false)
	j.LastRuns = []Run{r}
	j.LastRuns[0].FinishedAt = nil
	valid(t, j, false)
	j.LastRuns[0] = Run{ID: "a", Trigger: Play, EventAt: at, Result: Skipped, Reason: SourceEmpty}
	valid(t, j, true)
}
func TestPolicy(t *testing.T) {
	j := weekly()
	if !j.AutomaticEnabled() {
		t.Fatal("not eligible")
	}
	for _, reason := range []Reason{SourceEmpty, AlreadyRunning, ScheduleMissed} {
		if ShouldBlock(Skipped, reason) {
			t.Fatal(reason)
		}
	}
	for _, reason := range []Reason{"authorization", "source_unreachable", "target_unavailable", "insufficient_space", "rsync", "host_key_changed", "uuid_changed", "publish", "rotation", "future_failure"} {
		if !ShouldBlock(Failed, reason) {
			t.Fatal(reason)
		}
	}
	if !ShouldBlock(Interrupted, "restart") || ShouldBlock(Running, "") || ShouldBlock(Success, "") {
		t.Fatal("policy")
	}
	j.Blocked = true
	valid(t, j, true)
	if j.AutomaticEnabled() || !j.Schedule.Enabled {
		t.Fatal("blocked schedule")
	}
}
