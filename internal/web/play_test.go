package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/drdevilster-wq/backuppanelGO/internal/jobs"
	"github.com/drdevilster-wq/backuppanelGO/internal/transfer"
)

type testPlayer struct {
	calls    int
	release  chan struct{}
	finished chan error
}

func (p *testPlayer) PlayPlan(context.Context, uint64) (jobs.PlayPlan, error) {
	return jobs.PlayPlan{Revision: "revision", Running: 2, Oldest: "2026-02-01_0300"}, nil
}
func (p *testPlayer) Play(ctx context.Context, id uint64, plan jobs.PlayPlan, started func(string)) (transfer.Result, error) {
	p.calls++
	if plan.Revision != "revision" {
		return transfer.Result{}, jobs.ErrStale
	}
	started("attempt")
	select {
	case <-p.release:
	case <-ctx.Done():
	}
	p.finished <- ctx.Err()
	return transfer.Result{}, ctx.Err()
}

func TestPlayAfterDisconnect(t *testing.T) {
	service, stop := context.WithCancel(context.Background())
	defer stop()
	var storage sync.RWMutex
	var workers sync.WaitGroup
	p := &testPlayer{release: make(chan struct{}), finished: make(chan error, 1)}
	mux := http.NewServeMux()
	playRoutes(service, mux, p, &storage, nil, &workers)
	call := func(method, body string, want int) string {
		t.Helper()
		client, cancel := context.WithCancel(context.Background())
		defer cancel()
		req := httptest.NewRequest(method, "/api/jobs/1/play", strings.NewReader(body)).WithContext(client)
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		if w.Code != want {
			t.Fatalf("status %d expected %d", w.Code, want)
		}
		return w.Body.String()
	}
	plan := call("GET", "", 200)
	if !json.Valid([]byte(plan)) {
		t.Fatal(plan)
	}
	call("POST", `{"plan":`+plan+`}`, 400)
	body := `{"confirmed":true,"plan":` + plan + `}`
	call("POST", body+"{}", 400)
	if p.calls != 0 {
		t.Fatal("unconfirmed")
	}
	call("POST", strings.Replace(body, `"revision":"revision"`, `"revision":"old"`, 1), 409)
	call("POST", body, 202)
	if !storage.TryLock() {
		t.Fatal("unrelated disks locked during backup")
	}
	storage.Unlock()
	close(p.release)
	select {
	case err := <-p.finished:
		if err != nil {
			t.Fatal("client disconnect stopped backup", err)
		}
	case <-time.After(time.Second):
		t.Fatal("worker did not finish")
	}
	workers.Wait()
	if p.calls != 2 {
		t.Fatal(p.calls)
	}
}
