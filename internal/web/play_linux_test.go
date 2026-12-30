package web

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/drdevilster-wq/backuppanelGO/internal/config"
	"github.com/drdevilster-wq/backuppanelGO/internal/jobs"
	"github.com/drdevilster-wq/backuppanelGO/internal/source"
)

func TestPlayOnUnmountedDisk(t *testing.T) {
	dir := t.TempDir()
	store, err := config.Create(dir)
	if err != nil {
		t.Fatal(err)
	}
	err = store.Update(func(c *config.Config) error {
		c.NextJobID = 2
		c.Jobs = []config.Job{{ID: 1, Name: "test", Mode: config.Manual,
			Source:      source.Config{Host: "192.0.2.1", Protocol: source.SSH, SSH: &source.SSHOptions{Login: "alice", Password: "hidden-marker"}, Path: "/srv/test"},
			Destination: config.Destination{Path: "/mnt/panel97-unmounted/example", UUID: "abcdef00-1234-5678-abcd-000000000001"}, LastRuns: []config.Run{}}}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	var workers sync.WaitGroup
	journal := newJournal(dir)
	h := serviceRoutes(context.Background(), jobs.New(store), journal, &workers)
	call := func(method, body string, want int) string {
		t.Helper()
		req := httptest.NewRequest(method, "/api/jobs/1/play", strings.NewReader(body))
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != want || strings.Contains(w.Body.String(), "hidden-marker") {
			t.Fatalf("status %d expected %d or private field returned", w.Code, want)
		}
		return w.Body.String()
	}
	plan := call("GET", "", 200)
	body := `{"confirmed":true,"plan":` + plan + `}`
	call("POST", body, 202)
	workers.Wait()
	store, err = config.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	c, err := store.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	job := c.Jobs[0]
	if job.ActiveRun != nil || job.Recovery != nil || job.Blocked || job.LastSuccess != nil || len(job.LastRuns) != 1 || job.LastRuns[0].Reason != config.DiskUnmounted {
		t.Fatal("incorrect state", job.LastRuns)
	}
	events, err := journal.recent()
	if err != nil || len(events) != 2 {
		t.Fatal(err, len(events))
	}
	for _, e := range events {
		raw, _ := json.Marshal(e)
		if e.Attempt != job.LastRuns[0].ID || strings.Contains(string(raw), "hidden-marker") {
			t.Fatal("wrong journal entry")
		}
	}
	call("POST", body, 409)
	workers.Wait()
}
