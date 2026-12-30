package web

import (
	"context"
	"errors"
	"github.com/drdevilster-wq/backuppanelGO/internal/transfer"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type compareStub struct {
	calls int
	err   error
}

func (s *compareStub) Compare(context.Context, uint64) (transfer.Comparison, error) {
	s.calls++
	return transfer.Comparison{Equal: transfer.FileGroup{Count: 1, Names: []string{"hidden-marker"}}}, s.err
}
func TestCompareHTTP(t *testing.T) {
	mux := http.NewServeMux()
	s := &compareStub{}
	compareRoute(mux, s, nil)
	call := func(method, suffix string, want int) string {
		t.Helper()
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest(method, "/api/jobs/7/compare"+suffix, nil))
		if w.Code != want {
			t.Fatal(w.Code)
		}
		return w.Body.String()
	}
	call("GET", "?confirmed=true", 405)
	call("POST", "", 400)
	if s.calls != 0 {
		t.Fatal("unconfirmed comparison")
	}
	if !strings.Contains(call("POST", "?confirmed=true", 200), "hidden-marker") {
		t.Fatal("missing report")
	}
	s.err = errors.New("hidden-marker")
	if strings.Contains(call("POST", "?confirmed=true", 502), "hidden-marker") {
		t.Fatal("partial report or raw error")
	}
}
