package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"sync"

	"github.com/drdevilster-wq/backuppanelGO/internal/config"
	"github.com/drdevilster-wq/backuppanelGO/internal/jobs"
	"github.com/drdevilster-wq/backuppanelGO/internal/target"
	"github.com/drdevilster-wq/backuppanelGO/internal/transfer"
)

type player interface {
	PlayPlan(context.Context, uint64) (jobs.PlayPlan, error)
	Play(context.Context, uint64, jobs.PlayPlan, func(string)) (transfer.Result, error)
}

func playMessage(err error) string {
	var failure *transfer.Failure
	switch {
	case errors.Is(err, jobs.ErrRunSave), errors.Is(err, config.ErrPublished), errors.Is(err, config.ErrConflict):
		return "Проверьте config.json и состояние диска. Сохранение состояния не подтверждено."
	case errors.Is(err, jobs.ErrActive), errors.Is(err, transfer.ErrBusy):
		return "Задание уже занято."
	case errors.Is(err, jobs.ErrBlocked):
		return "Сначала разберите причину блокировки."
	case errors.Is(err, jobs.ErrStale), errors.Is(err, transfer.ErrRotationChanged):
		return "Условия запуска изменились. Обновите список и подтвердите запуск заново."
	case errors.Is(err, jobs.ErrMissing):
		return "Задание удалено."
	case errors.Is(err, target.ErrPBSConflict):
		return "Конфликт с хранилищем PBS. Проверьте назначение и выберите другой каталог."
	case errors.Is(err, target.ErrUUIDChanged):
		return "UUID изменился. Проверьте привязку диска."
	case errors.Is(err, target.ErrUnmounted):
		return "Диск назначения не смонтирован."
	case errors.Is(err, target.ErrFolderMissing):
		return "Нет каталога назначения. Проверьте путь в редакторе."
	case errors.Is(err, transfer.ErrLayout):
		return "Проверьте маркер и структуру поколений."
	case errors.Is(err, transfer.ErrSMBSource):
		return "Не удалось открыть источник SMB. Проверьте подключение, путь и права доступа."
	case errors.Is(err, transfer.ErrSpace):
		return "Недостаточно места на диске назначения."
	case errors.Is(err, context.Canceled):
		return "Выполнение прервано."
	case errors.As(err, &failure):
		return fmt.Sprintf("Ошибка rsync, код %d. Проверьте источник и назначение.", failure.Code)
	default:
		return "Не удалось выполнить операцию. Проверьте источник, диск, хранилища PBS и конфигурацию."
	}
}

func playRoutes(ctx context.Context, mux *http.ServeMux, svc player, storage *sync.RWMutex, j *journal, workers *sync.WaitGroup) {
	mux.HandleFunc("/api/jobs/{id}/play", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		id, err := strconv.ParseUint(r.PathValue("id"), 10, 64)
		if err != nil || id == 0 {
			http.NotFound(w, r)
			return
		}
		if r.Method == "GET" {
			p, err := svc.PlayPlan(r.Context(), id)
			if err != nil {
				http.Error(w, playMessage(err), 409)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(p)
			return
		}
		if r.Method != "POST" {
			http.Error(w, "Метод не поддерживается.", 405)
			return
		}
		var input struct {
			Confirmed bool
			Plan      jobs.PlayPlan
		}
		d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10))
		d.DisallowUnknownFields()
		if d.Decode(&input) != nil || d.Decode(new(any)) != io.EOF || !input.Confirmed || input.Plan.Revision == "" {
			http.Error(w, "Требуется подтверждение запуска.", 400)
			return
		}
		// Serialize admission with mounts. Once ActiveRun is visible diskUsage
		// protects just this disk, leaving other mount operations available.
		storage.RLock()
		defer storage.RUnlock()
		if ctx.Err() != nil || r.Context().Err() != nil {
			http.Error(w, "Запуск отменён.", 503)
			return
		}
		ready := make(chan error, 1)
		workers.Add(1)
		go func() {
			defer workers.Done()
			var attempt string
			result, err := svc.Play(ctx, id, input.Plan, func(key string) {
				attempt = key
				msg := "Подтверждён запуск зеркала."
				if input.Plan.Mode == config.Scheduled {
					msg = "Подтверждено создание поколения."
					if input.Plan.Oldest != "" {
						msg += " После успешной публикации удалить " + input.Plan.Oldest + "."
					}
				}
				if input.Plan.Running > 0 {
					msg += fmt.Sprintf(" Других активных заданий %d.", input.Plan.Running)
				}
				j.record(id, key, "Запуск", msg)
				ready <- nil
			})
			if attempt == "" {
				if err == nil {
					err = jobs.ErrStale
				}
				j.record(id, "", "Запуск", playMessage(err))
				ready <- err
				return
			}
			msg := backupResult(result, err)
			j.record(id, attempt, "Результат", msg)
		}()
		if err := <-ready; err != nil {
			http.Error(w, playMessage(err), 409)
			return
		}
		w.WriteHeader(http.StatusAccepted)
	})
}

func backupResult(result transfer.Result, err error) string {
	msg := "Копирование завершено."
	switch {
	case err != nil:
		msg = playMessage(err)
	case result.Empty:
		msg = "Пропущено. Источник пуст."
	case result.Generation != "":
		msg = "Опубликовано " + result.Generation + "."
		if result.Retired != "" {
			msg += " Удалено " + result.Retired + "."
		}
	}
	return msg
}
