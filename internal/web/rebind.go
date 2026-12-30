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
	"github.com/drdevilster-wq/backuppanelGO/internal/target"
	"github.com/drdevilster-wq/backuppanelGO/internal/transfer"
)

type bindingService interface {
	Binding(context.Context, uint64, *jobs.BindingPlan) (jobs.BindingPlan, error)
}

func bindingRoutes(mux *http.ServeMux, s bindingService, storage *sync.RWMutex, j *journal) {
	mux.HandleFunc("/api/jobs/{id}/binding", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		id, err := strconv.ParseUint(r.PathValue("id"), 10, 64)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		var input struct {
			Plan      jobs.BindingPlan
			Confirmed bool
		}
		var confirmed *jobs.BindingPlan
		switch r.Method {
		case "POST":
			d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
			d.DisallowUnknownFields()
			if d.Decode(&input) != nil || d.Decode(new(any)) != io.EOF || !input.Confirmed || input.Plan.JobID != id {
				http.Error(w, "Подтвердите привязку выбранного задания.", 400)
				return
			}
			confirmed = &input.Plan
		case "GET":
		default:
			http.Error(w, "Метод не поддерживается.", 405)
			return
		}
		storage.RLock()
		defer storage.RUnlock()
		p, err := s.Binding(r.Context(), id, confirmed)
		if err != nil {
			msg := "Проверьте диск, путь, отсутствие пересечений с PBS и другими заданиями."
			switch {
			case errors.Is(err, jobs.ErrBindingSave):
				msg = "Ошибка записи конфигурации. Сверьте config.json и маркер перед повторной привязкой."
			case errors.Is(err, jobs.ErrUnchanged):
				msg = "UUID совпадает с сохранённым. Перепривязка не требуется."
			case errors.Is(err, jobs.ErrBlocked):
				msg = "Сначала разберите прерванную попытку на исходном диске."
			case errors.Is(err, jobs.ErrActive):
				msg = "Задание занято."
			case errors.Is(err, target.ErrFolderMissing):
				msg = "Каталог отсутствует. Выберите новый путь в редакторе."
			case errors.Is(err, target.ErrUnmounted):
				msg = "Проверьте монтирование диска и доступность его UUID."
			case errors.Is(err, transfer.ErrLayout):
				msg = "Маркер или поколения не соответствуют заданию. Проверьте копию вручную или задайте новый каталог в редакторе."
			case errors.Is(err, jobs.ErrStale), errors.Is(err, transfer.ErrRotationChanged):
				msg = "Состояние изменилось. Повторите проверку."
			}
			if confirmed != nil {
				j.record(id, "", "Привязка диска", msg)
			}
			http.Error(w, msg, 409)
			return
		}
		if confirmed == nil {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(p)
			return
		}
		j.record(id, "", "Привязка диска", "Подтверждена привязка "+p.Path+" · UUID "+p.OldUUID+" → "+p.NewUUID)
		w.WriteHeader(http.StatusNoContent)
	})
}
