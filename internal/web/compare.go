package web

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"

	"github.com/drdevilster-wq/backuppanelGO/internal/jobs"
	"github.com/drdevilster-wq/backuppanelGO/internal/target"
	"github.com/drdevilster-wq/backuppanelGO/internal/transfer"
)

type comparer interface {
	Compare(context.Context, uint64) (transfer.Comparison, error)
}

func compareRoute(mux *http.ServeMux, svc comparer, j *journal) {
	mux.HandleFunc("POST /api/jobs/{id}/compare", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		id, err := strconv.ParseUint(r.PathValue("id"), 10, 64)
		if err != nil || id == 0 || r.URL.Query().Get("confirmed") != "true" {
			http.Error(w, "Подтвердите сравнение по контрольным суммам.", 400)
			return
		}
		var key [8]byte
		if _, err = rand.Read(key[:]); err != nil {
			http.Error(w, "Не удалось начать проверку.", 500)
			return
		}
		attempt := hex.EncodeToString(key[:])
		j.record(id, attempt, "Сравнение", "Подтверждена проверка содержимого файлов.")
		report, err := svc.Compare(r.Context(), id)
		if err != nil {
			code, msg := 409, "Задание занято. Дождитесь завершения операции."
			switch {
			case errors.Is(err, jobs.ErrActive), errors.Is(err, jobs.ErrMeasuring), errors.Is(err, transfer.ErrBusy):
			case errors.Is(err, jobs.ErrMissing):
				code, msg = 404, "Задание удалено. Обновите список."
			case errors.Is(err, jobs.ErrBlocked):
				msg = "Сначала разберите причину блокировки задания."
			case errors.Is(err, transfer.ErrNoGeneration):
				msg = "Ещё нет опубликованного поколения."
			case errors.Is(err, transfer.ErrLayout):
				msg = "Проверьте маркер и структуру поколений."
			case errors.Is(err, target.ErrUUIDChanged), errors.Is(err, target.ErrUnmounted), errors.Is(err, target.ErrFolderMissing):
				msg = "Проверьте монтирование, UUID и каталог назначения."
			case errors.Is(err, context.Canceled):
				code, msg = 408, "Сравнение отменено."
			default:
				code, msg = 502, "Сравнение не завершено. Проверьте доступность источника и назначения, права чтения и состояние файлов."
			}
			j.record(id, attempt, "Сравнение", msg)
			http.Error(w, msg, code)
			return
		}
		j.record(id, attempt, "Сравнение", fmt.Sprintf("Совпадают %d, различаются %d, только в источнике %d, только в копии %d.", report.Equal.Count, report.Changed.Count, report.SourceOnly.Count, report.BackupOnly.Count))
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(report)
	})
}
