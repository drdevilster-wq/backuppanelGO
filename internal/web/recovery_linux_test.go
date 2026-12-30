package web

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/drdevilster-wq/backuppanelGO/internal/config"
	"github.com/drdevilster-wq/backuppanelGO/internal/jobs"
	"github.com/drdevilster-wq/backuppanelGO/internal/source"
)

func TestRecoveryHTTP(t *testing.T) {
	dir := t.TempDir()
	store, err := config.Create(dir)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	run := config.Run{ID: "test", Trigger: config.Play, StartedAt: &now, EventAt: now, Result: config.Running}
	err = store.Update(func(c *config.Config) error {
		c.NextJobID = 2
		c.Jobs = []config.Job{{ID: 1, Name: "test", Mode: config.Manual, Source: source.Config{Host: "192.0.2.1", Protocol: source.SSH, SSH: &source.SSHOptions{Login: "alice", Password: "hidden-marker"}, Path: "/srv/test"}, Destination: config.Destination{Path: "/mnt/test/example", UUID: "abcdef00-1234-5678-abcd-000000000001"}, LastRuns: []config.Run{run}, ActiveRun: &config.ActiveRun{Run: run, Phase: config.Copying}}}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = jobs.New(store).InterruptActive(); err != nil {
		t.Fatal(err)
	}
	store, err = config.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	h := handler(jobs.New(store))
	call := func(method string, body []byte, code int) []byte {
		t.Helper()
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(method, "/api/jobs/1/recovery", bytes.NewReader(body)))
		if w.Code != code || bytes.Contains(w.Body.Bytes(), []byte("hidden-marker")) {
			t.Fatalf("status %d expected %d", w.Code, code)
		}
		return w.Body.Bytes()
	}
	p := call("GET", nil, 200)
	request := map[string]any{"plan": json.RawMessage(p), "action": "skip"}
	raw, _ := json.Marshal(request)
	call("POST", raw, 400)
	request["confirmed"] = true
	raw, _ = json.Marshal(request)
	call("POST", raw, 200)
	call("POST", raw, 409)
	c, err := store.Snapshot()
	if err != nil || c.Jobs[0].Blocked || c.Jobs[0].LastRuns[0].Reason != config.OperatorSkip {
		t.Fatal("failed to skip", err)
	}
}
