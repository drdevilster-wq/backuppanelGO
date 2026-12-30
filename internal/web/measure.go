package web

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/drdevilster-wq/backuppanelGO/internal/jobs"
	"github.com/drdevilster-wq/backuppanelGO/internal/usage"
)

type measurer interface {
	Measure(context.Context, uint64) (usage.Totals, error)
}

func measureRoute(mux *http.ServeMux, svc measurer, j *journal) {
	mux.HandleFunc("POST /api/jobs/{id}/size", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		id, err := strconv.ParseUint(r.PathValue("id"), 10, 64)
		if err != nil || id == 0 || r.URL.Query().Get("confirmed") != "true" {
			http.Error(w, "Требуется подтверждение расчёта.", 400)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Hour)
		defer cancel()
		var key [8]byte
		if _, err = rand.Read(key[:]); err != nil {
			http.Error(w, "Не удалось начать расчёт.", 500)
			return
		}
		attempt := hex.EncodeToString(key[:])
		j.record(id, attempt, "Размер", "Подтверждён расчёт объёма источника.")
		total, err := svc.Measure(ctx, id)
		if err != nil {
			code, msg := 502, "Не удалось прочитать источник. Проверьте подключение и права доступа."
			switch {
			case errors.Is(err, jobs.ErrMeasuring):
				code, msg = 409, "Расчёт этого задания ещё не завершён."
			case errors.Is(err, jobs.ErrMissing):
				code, msg = 404, "Задание удалено. Обновите список."
			case errors.Is(err, usage.ErrKey):
				code, msg = 409, "Проверьте ключ SSH в редакторе задания."
			case errors.Is(err, context.Canceled):
				code, msg = 408, "Расчёт отменён."
			case errors.Is(err, context.DeadlineExceeded):
				code, msg = 504, "Время расчёта истекло."
			}
			j.record(id, attempt, "Размер", msg)
			http.Error(w, msg, code)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(total)
	})
}
