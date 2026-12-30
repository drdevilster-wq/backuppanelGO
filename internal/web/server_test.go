package web

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/drdevilster-wq/backuppanelGO/internal/jobs"
)

type stub struct{ err error }

func (s stub) List() ([]jobs.View, error) { return []jobs.View{{ID: 1, Name: "test"}}, s.err }

func TestRoutes(t *testing.T) {
	h := handler(stub{})
	for _, tc := range []struct {
		method, path string
		code         int
		body         string
	}{
		{"GET", "/", 200, "Панель копирования"},
		{"GET", "/static/panel.css", 200, "prefers-color-scheme: dark"},
		{"GET", "/static/panel.js", 200, "/api/jobs"},
		{"GET", "/api/jobs", 200, `"name":"test"`},
		{"GET", "/config.json", 404, ""},
		{"GET", "/static/config.json", 404, ""},
		{"POST", "/api/jobs", 405, ""},
	} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(tc.method, tc.path, nil))
		if w.Code != tc.code || !strings.Contains(w.Body.String(), tc.body) {
			t.Errorf("%s %s: %d %q", tc.method, tc.path, w.Code, w.Body.String())
		}
	}
}

func TestListError(t *testing.T) {
	w := httptest.NewRecorder()
	handler(stub{errors.New("private")}).ServeHTTP(w, httptest.NewRequest("GET", "/api/jobs", nil))
	if w.Code != 500 || strings.Contains(w.Body.String(), "private") {
		t.Fatal(w)
	}
}

func TestShutdown(t *testing.T) {
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- serve(ctx, ln, handler(stub{})) }()
	client := http.Client{Timeout: 3 * time.Second}
	resp, err := client.Get("http://" + ln.Addr().String() + "/")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("server did not stop")
	}
}
