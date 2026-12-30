package web

import (
	"bytes"
	"encoding/json"

	"io"
	"log"
	"net/http"

	"github.com/drdevilster-wq/backuppanelGO/internal/config"
	"github.com/drdevilster-wq/backuppanelGO/internal/jobs"
	"path/filepath"
	"sync"
	"time"
)

// Messages are fixed by the panel. Never include request bodies, raw errors or utility output.
type event struct {
	At      time.Time `json:"at"`
	Job     uint64    `json:"job"`
	Attempt string    `json:"attempt,omitempty"`
	Stage   string    `json:"stage"`
	Message string    `json:"message"`
}
type journal struct {
	mu   sync.Mutex
	path string
}

func newJournal(dir string) *journal { return &journal{path: filepath.Join(dir, "error.log")} }

func (j *journal) record(id uint64, attempt, stage, message string) {
	if j == nil {
		return
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	f, err := openLog(j.path)
	if err == nil {
		err = json.NewEncoder(f).Encode(event{time.Now().UTC(), id, attempt, stage, message})
		if e := f.Close(); err == nil {
			err = e
		}
	}
	if err != nil {
		log.Printf("error.log: %v", err)
	}
}

func (j *journal) recent() ([]event, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	f, err := openLog(j.path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	end, err := f.Seek(0, io.SeekEnd)
	if err != nil {
		return nil, err
	}
	start := max(int64(0), end-256*1024)
	data, err := io.ReadAll(io.NewSectionReader(f, start, end-start))
	if err != nil {
		return nil, err
	}
	lines := bytes.Split(data, []byte{'\n'})
	if start > 0 {
		lines = lines[1:]
	}
	result := []event{}
	for i := len(lines) - 1; i >= 0 && len(result) < 100; i-- {
		var e event
		if json.Unmarshal(lines[i], &e) == nil && !e.At.IsZero() {
			result = append(result, e)
		}
	}
	return result, nil
}

func (j *journal) serve(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	events, err := j.recent()
	if err != nil {
		http.Error(w, "Не удалось прочитать error.log.", 500)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(events)
}

func (j *journal) schedule(e jobs.ScheduleEvent) {
	if e.ID == 0 {
		log.Print("scheduler: could not persist schedule state")
		j.record(0, "", "Планировщик", "Ошибка сохранения расписаний. Проверьте config.json. Запуски не начаты.")
		return
	}
	prefix := e.Slot.UTC().Format("02.01.2006 15:04 UTC · ")
	msg := "Плановый запуск."
	switch {
	case e.Skip == config.AlreadyRunning:
		msg = "Пропущено. Задание занято."
	case e.Skip == config.ScheduleMissed:
		msg = "Пропущено. Время запуска прошло."
	case e.Result != nil:
		msg = backupResult(*e.Result, e.Err)
	}
	j.record(e.ID, e.Attempt, "Расписание", prefix+msg)
}
