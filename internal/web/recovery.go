package web

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"sync"

	"github.com/drdevilster-wq/backuppanelGO/internal/jobs"
	"github.com/drdevilster-wq/backuppanelGO/internal/transfer"
)

func recoveryRoutes(ctx context.Context, mux *http.ServeMux, s *jobs.Service, storage *sync.RWMutex, j *journal) {
	mux.HandleFunc("/api/jobs/{id}/recovery", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		id, err := strconv.ParseUint(r.PathValue("id"), 10, 64)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		var input struct {
			Plan      transfer.RecoveryPlan
			Action    string
			Confirmed bool
		}
		actions := map[string]string{"skip": "Пропустить", "resume": "Продолжить", "rotate": "Удалить старейшее поколение", "finalize": "Завершить публикацию"}
		switch r.Method {
		case "POST":
			d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
			d.DisallowUnknownFields()
			if d.Decode(&input) != nil || d.Decode(new(any)) != io.EOF || !input.Confirmed || actions[input.Action] == "" {
				http.Error(w, "Требуется подтверждение действия.", 400)
				return
			}
		case "GET":
		default:
			http.Error(w, "Метод не поддерживается.", 405)
			return
		}
		storage.RLock()
		defer storage.RUnlock()
		p, err := s.RecoveryPlan(r.Context(), id)
		if err != nil || r.Method == "POST" && (input.Plan != p || !p.Allows(input.Action)) {
			http.Error(w, "Не удалось подтвердить состояние задания. Проверьте диск, UUID, маркер и каталоги. Откройте восстановление заново.", 409)
			return
		}
		if r.Method == "GET" {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(p)
			return
		}
		label := actions[input.Action]
		if input.Action == "rotate" {
			label += " " + p.Oldest
		}
		j.record(id, p.Attempt, "Восстановление", label)
		result, err := s.Recover(ctx, id, p, input.Action)
		message := "Восстановление завершено."
		code := 200
		switch {
		case errors.Is(err, jobs.ErrRecoverySave):
			message = "Ошибка сохранения результата. Проверьте config.json и состояние диска перед повтором."
			code = 500
		case errors.Is(err, transfer.ErrAwaitRotation):
			message = "Копия опубликована. Откройте восстановление для подтверждения ротации."
		case errors.Is(err, transfer.ErrEmptyResume):
			message = "Источник пуст. Незавершённая копия сохранена."
			code = 409
		case err != nil:
			message = "Восстановление не завершено. Проверьте источник, диск и состояние задания."
			code = 409
		case input.Action == "skip":
			message = "Попытка пропущена."
		case result.Empty:
			message = "Источник пуст. Зеркало пропущено."
		}
		j.record(id, p.Attempt, "Восстановление", message)
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(code)
		_, _ = io.WriteString(w, message)
	})
}
