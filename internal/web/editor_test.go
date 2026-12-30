package web

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/drdevilster-wq/backuppanelGO/internal/config"
	"github.com/drdevilster-wq/backuppanelGO/internal/jobs"
	"github.com/drdevilster-wq/backuppanelGO/internal/source"
	"github.com/drdevilster-wq/backuppanelGO/internal/target"
)

type fakeEditor struct {
	editorService
	creates int
}

func (f *fakeEditor) Edit(uint64) (jobs.Draft, jobs.Revision, error) {
	return jobs.Draft{Source: source.Config{SSH: &source.SSHOptions{Login: "user", Password: "hidden-marker"}}}, jobs.Revision{}, nil
}
func (f *fakeEditor) Preview(context.Context, jobs.Revision, source.Config, *source.SSHConfirmation) (source.Result, error) {
	return source.Result{Status: source.OK, Empty: true, Entries: []source.Entry{}}, nil
}
func (f *fakeEditor) CheckSaved(context.Context, uint64) (source.Result, target.Report, error) {
	return source.Result{Status: source.Denied}, target.Report{}, jobs.ErrSource
}
func (f *fakeEditor) Create(_ context.Context, d jobs.Draft) (jobs.Result, error) {
	if !d.ConfirmMirrorRisk {
		return jobs.Result{Target: target.PrepareResult{Status: target.StatusConfirmation}}, jobs.ErrConfirm
	}
	f.creates++
	return jobs.Result{}, nil
}
func (f *fakeEditor) Delete(_ context.Context, _ jobs.Revision, confirm bool) error {
	if !confirm {
		return jobs.ErrConfirm
	}
	return config.ErrPublished
}

func postEditor(t *testing.T, h http.Handler, action string, q editorRequest, code int) string {
	t.Helper()
	buf, err := json.Marshal(q)
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("POST", "/api/editor/"+action, bytes.NewReader(buf)))
	if w.Code != code || strings.Contains(w.Body.String(), "hidden-marker") || strings.Contains(w.Body.String(), "password") {
		t.Fatalf("%s: %d %s", action, w.Code, w.Body.String())
	}
	return w.Body.String()
}

func openTestEditor(t *testing.T, h http.Handler, id uint64) editorRequest {
	t.Helper()
	data := postEditor(t, h, "open", editorRequest{ID: id}, 200)
	var res struct{ Token string }
	if json.Unmarshal([]byte(data), &res) != nil || res.Token == "" {
		t.Fatal("missing token")
	}
	return editorRequest{Token: res.Token}
}

func TestEditorLifecycle(t *testing.T) {
	m := http.NewServeMux()
	f := &fakeEditor{}
	editorRoutes(m, f, &sync.RWMutex{}, nil)
	q := openTestEditor(t, m, 0)
	q.Draft.Source = source.Config{Host: "192.0.2.1", Protocol: source.SSH, SSH: &source.SSHOptions{Password: "hidden-marker"}}
	postEditor(t, m, "save", q, 409)
	postEditor(t, m, "preview", q, 200)
	q.Draft.Source.Path = "/other"
	postEditor(t, m, "save", q, 409)
	q.Draft.Source.Path = ""
	if !strings.Contains(postEditor(t, m, "save", q, 200), "mirror") {
		t.Fatal("no mirror warning")
	}
	q.Draft.ConfirmMirrorRisk = true
	postEditor(t, m, "save", q, 200)
	postEditor(t, m, "save", q, 409)
	if f.creates != 1 {
		t.Fatal(f.creates)
	}
	q = openTestEditor(t, m, 1)
	postEditor(t, m, "cancel", q, 200)
	postEditor(t, m, "delete", q, 409)
	q = openTestEditor(t, m, 1)
	postEditor(t, m, "delete", q, 409)
	q.Confirm = true
	if !strings.Contains(postEditor(t, m, "delete", q, 200), "warning") {
		t.Fatal("missing publication warning")
	}
	postEditor(t, m, "delete", q, 409)
}
