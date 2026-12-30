package web

import (
	"context"
	"errors"
	"github.com/drdevilster-wq/backuppanelGO/internal/usage"
	"net/http/httptest"
	"strings"
	"testing"
)

type fakeMeasure struct{ stub }

func (fakeMeasure) Measure(ctx context.Context, id uint64) (usage.Totals, error) {
	if id == 2 {
		return usage.Totals{}, errors.New("secret marker")
	}
	return usage.Totals{Bytes: 123, Files: 2}, nil
}

func TestMeasureJournal(t *testing.T) {
	j := newJournal(t.TempDir())
	h := routes(fakeMeasure{}, j)
	for _, tc := range []struct {
		path string
		code int
		text string
	}{
		{"/api/jobs/1/size", 400, ""},
		{"/api/jobs/1/size?confirmed=true", 200, `"bytes":"123"`},
		{"/api/jobs/2/size?confirmed=true", 502, ""},
	} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("POST", tc.path, nil))
		if w.Code != tc.code || strings.Contains(w.Body.String(), "secret") || !strings.Contains(w.Body.String(), tc.text) {
			t.Fatal(w)
		}
	}
	events, err := j.recent()
	if err != nil || len(events) != 3 || events[0].Job != 2 || events[0].Attempt != events[1].Attempt || strings.Contains(events[0].Message, "secret") {
		t.Fatal(events, err)
	}
	for i := range 110 {
		j.record(uint64(i), "", "test", "test")
	}
	events, err = j.recent()
	if err != nil || len(events) != 100 || events[0].Job != 109 {
		t.Fatal(err, len(events))
	}
}
