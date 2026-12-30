package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/drdevilster-wq/backuppanelGO/internal/jobs"
)

type bindingStub struct{ writes int }

func (s *bindingStub) Binding(_ context.Context, id uint64, confirmed *jobs.BindingPlan) (jobs.BindingPlan, error) {
	if confirmed != nil {
		s.writes++
	}
	return jobs.BindingPlan{JobID: id, OldUUID: "old", NewUUID: "new"}, nil
}
func TestBindingConfirmation(t *testing.T) {
	mux := http.NewServeMux()
	svc := &bindingStub{}
	bindingRoutes(mux, svc, &sync.RWMutex{}, nil)
	call := func(method, body string, want int) string {
		t.Helper()
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest(method, "/api/jobs/7/binding", strings.NewReader(body)))
		if w.Code != want {
			t.Fatalf("got %d want %d", w.Code, want)
		}
		return w.Body.String()
	}
	plan := call("GET", "", 200)
	if !json.Valid([]byte(plan)) || !strings.Contains(plan, "new") {
		t.Fatal(plan)
	}
	call("POST", `{"plan":`+plan+`}`, 400)
	call("POST", `{"confirmed":true,"plan":{"job_id":8}}`, 400)
	request := `{"confirmed":true,"plan":` + plan + `}`
	call("POST", request+"{}", 400)
	if svc.writes != 0 {
		t.Fatal("unconfirmed write")
	}
	call("POST", request, 204)
	if svc.writes != 1 {
		t.Fatal("missing confirmation")
	}
}
