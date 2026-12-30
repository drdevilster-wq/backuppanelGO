package web

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"log"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/drdevilster-wq/backuppanelGO/internal/jobs"
)

const address = "0.0.0.0:8008"

//go:embed index.html panel.css panel.js editor.js editor.css disks.html disks.js
var assets embed.FS

type jobList interface {
	List() ([]jobs.View, error)
}

func handler(service jobList) http.Handler { return routes(service, nil) }
func routes(service jobList, j *journal) http.Handler {
	return serviceRoutes(context.Background(), service, j, new(sync.WaitGroup))
}
func serviceRoutes(ctx context.Context, service jobList, j *journal, workers *sync.WaitGroup) http.Handler {
	return routesWithStorage(ctx, service, j, workers, new(sync.RWMutex))
}
func routesWithStorage(ctx context.Context, service jobList, j *journal, workers *sync.WaitGroup, storage *sync.RWMutex) http.Handler {
	mux := http.NewServeMux()
	for route, name := range map[string]string{"GET /static/editor.js": "editor.js", "GET /static/editor.css": "editor.css", "GET /disks": "disks.html", "GET /static/disks.js": "disks.js", "GET /{$}": "index.html", "GET /static/panel.css": "panel.css", "GET /static/panel.js": "panel.js"} {
		mux.HandleFunc(route, func(w http.ResponseWriter, r *http.Request) {
			http.ServeFileFS(w, r, assets, name)
		})
	}
	mux.HandleFunc("GET /api/jobs", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		list, err := service.List()
		if err != nil {
			http.Error(w, "Не удалось загрузить задания", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(list)
	})
	if j != nil {
		mux.HandleFunc("GET /api/log", j.serve)
	}
	if backend, ok := service.(measurer); ok {
		measureRoute(mux, backend, j)
	}
	diskRoutes(mux, service, storage, j)
	if backend, ok := service.(*jobs.Service); ok {
		recoveryRoutes(ctx, mux, backend, storage, j)
		bindingRoutes(mux, backend, storage, j)
		compareRoute(mux, backend, j)
		playRoutes(ctx, mux, backend, storage, j, workers)
	}
	if backend, ok := service.(editorService); ok {
		editorRoutes(mux, backend, storage, j)
	}
	return mux
}

func Run(ctx context.Context, service *jobs.Service, dir string) error {
	ln, err := net.Listen("tcp4", address)
	if err != nil {
		return err
	}
	log.Printf("backup-panel 0.9 beta listening on http://%s", ln.Addr())
	journal := newJournal(dir)
	pending, err := service.InterruptActive()
	if err != nil {
		ln.Close()
		return err
	}
	for id, attempt := range pending {
		journal.record(id, attempt, "Восстановление", "Запуск прерван. Требуется решение администратора.")
	}
	var workers sync.WaitGroup
	ctx, cancel := context.WithCancel(ctx)
	var storage sync.RWMutex
	h := routesWithStorage(ctx, service, journal, &workers, &storage)
	workers.Add(1)
	go func() {
		defer workers.Done()
		service.RunScheduler(ctx, storage.RLocker(), journal.schedule)
	}()
	err = serve(ctx, ln, h)
	cancel()
	if err != nil {
		return err
	}
	// Shutdown has drained the HTTP handlers, so no new workers can be added.
	done := make(chan struct{})
	go func() { workers.Wait(); close(done) }()
	select {
	case <-done:
		return nil
	case <-time.After(10 * time.Second):
		return errors.New("backup workers did not stop in time")
	}
}

func serve(ctx context.Context, ln net.Listener, h http.Handler) error {
	srv := &http.Server{BaseContext: func(net.Listener) context.Context { return ctx }, Handler: h, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 60 * time.Second}
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ln) }()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := srv.Shutdown(shutdown); err != nil {
			_ = srv.Close()
			return err
		}
		if err := <-done; !errors.Is(err, http.ErrServerClosed) {
			return err
		}
		log.Print("backup-panel stopped")
		return nil
	}
}
