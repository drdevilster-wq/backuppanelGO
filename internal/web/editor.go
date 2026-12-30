package web

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/drdevilster-wq/backuppanelGO/internal/config"
	"github.com/drdevilster-wq/backuppanelGO/internal/disks"
	"github.com/drdevilster-wq/backuppanelGO/internal/jobs"
	"github.com/drdevilster-wq/backuppanelGO/internal/source"
	"github.com/drdevilster-wq/backuppanelGO/internal/target"
)

type editorService interface {
	Edit(uint64) (jobs.Draft, jobs.Revision, error)
	CheckSaved(context.Context, uint64) (source.Result, target.Report, error)
	CheckDestination(context.Context, jobs.Revision, config.Destination, config.Mode, bool) (target.Report, error)
	Preview(context.Context, jobs.Revision, source.Config, *source.SSHConfirmation) (source.Result, error)
	Create(context.Context, jobs.Draft) (jobs.Result, error)
	Update(context.Context, jobs.Revision, jobs.Draft) (jobs.Result, error)
	Delete(context.Context, jobs.Revision, bool) error
}

type editorRequest struct {
	Token   string
	ID      uint64
	Draft   jobs.Draft
	Consent *source.SSHConfirmation
	Confirm bool
}

type editSession struct {
	sync.Mutex
	id       uint64
	revision jobs.Revision
	preview  [32]byte
	timer    *time.Timer
	closed   bool
}

func sourceStamp(src source.Config) [32]byte {
	raw, _ := json.Marshal(src)
	return sha256.Sum256(raw)
}

func editorRoutes(mux *http.ServeMux, svc editorService, storage *sync.RWMutex, j *journal) {
	var sessions sync.Map
	mux.HandleFunc("GET /api/folders", folders)
	mux.HandleFunc("POST /api/editor/{action}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
		defer cancel()
		var q editorRequest
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 128<<10))
		dec.DisallowUnknownFields()
		if dec.Decode(&q) != nil || dec.Decode(new(any)) != io.EOF {
			http.Error(w, "Некорректные данные формы.", 400)
			return
		}
		reply := func(v any) { w.Header().Set("Content-Type", "application/json"); _ = json.NewEncoder(w).Encode(v) }
		jobID := q.ID
		fail := func(err error) {
			message := editMessage(err)
			if errors.Is(err, jobs.ErrTarget) {
				message = "Назначение не прошло проверку."
			}
			var left *target.LeftBehindError
			if errors.As(err, &left) {
				message = "После сбоя сохранения на диске осталась созданная папка."
			}
			j.record(jobID, "", "Редактор", message)
			http.Error(w, editMessage(err), 409)
		}
		action := r.PathValue("action")
		if action == "open" {
			var d jobs.Draft
			session := &editSession{id: q.ID}
			if q.ID != 0 {
				var err error
				d, session.revision, err = svc.Edit(q.ID)
				if err != nil {
					fail(err)
					return
				}
				session.preview = sourceStamp(d.Source)
			}
			var key [24]byte
			if _, err := rand.Read(key[:]); err != nil {
				http.Error(w, "Не удалось открыть форму.", 500)
				return
			}
			token := hex.EncodeToString(key[:])
			session.timer = time.AfterFunc(45*time.Minute, func() { sessions.Delete(token) })
			sessions.Store(token, session)
			reply(map[string]any{"token": token, "name": d.Name, "mode": d.Mode, "schedule": d.Schedule, "destination": d.Destination, "source": jobs.Public(d.Source)})
			return
		}
		raw, ok := sessions.Load(q.Token)
		if !ok {
			fail(jobs.ErrStale)
			return
		}
		s := raw.(*editSession)
		jobID = s.id
		s.Lock()
		defer s.Unlock()
		if s.closed || ctx.Err() != nil {
			fail(jobs.ErrStale)
			return
		}
		closeSession := func() { s.closed = true; sessions.Delete(q.Token); s.timer.Stop() }
		d := q.Draft
		switch action {
		case "cancel", "check":
			if action == "cancel" {
				closeSession()
			}
			if s.id == 0 {
				reply(struct{}{})
				return
			}
			src, dst, err := svc.CheckSaved(ctx, s.id)
			if err != nil && src.Status == "" {
				src.Status = source.Failed
			}
			reply(map[string]any{"source": src, "target": dst})
		case "preview":
			s.preview = [32]byte{}
			res, err := svc.Preview(ctx, s.revision, d.Source, q.Consent)
			if err != nil {
				fail(err)
				return
			}
			if !res.OK() {
				j.record(s.id, "", "Источник", "Ошибка проверки: "+string(res.Status))
			} else if q.Consent != nil {
				j.record(s.id, "", "SSH", "Подтверждён ключ источника.")
			}
			if res.OK() {
				s.preview = sourceStamp(d.Source)
			}
			reply(res)
		case "target":
			report, err := svc.CheckDestination(ctx, s.revision, d.Destination, d.Mode, d.SelectExisting)
			if err != nil {
				fail(err)
				return
			}
			if !report.Safe {
				j.record(s.id, "", "Хранилище", "Назначение не прошло проверку.")
			}
			reply(report)
		case "save", "delete":
			var out jobs.Result
			var err error
			if action == "delete" {
				if s.id == 0 {
					fail(jobs.ErrMissing)
					return
				}
				err = svc.Delete(ctx, s.revision, q.Confirm)
			} else {
				if s.preview != sourceStamp(d.Source) {
					http.Error(w, "Проверьте источник перед сохранением.", 409)
					return
				}
				storage.RLock()
				defer storage.RUnlock()
				if s.id == 0 {
					out, err = svc.Create(ctx, d)
				} else {
					out, err = svc.Update(ctx, s.revision, d)
				}
			}
			switch {
			case errors.Is(err, config.ErrPublished):
				j.record(max(out.ID, s.id), "", "Конфигурация", "Файл заменён, сохранность после сбоя не подтверждена.")
				closeSession()
				reply(map[string]string{"warning": "Файл уже заменён. Сохранность после сбоя питания не подтверждена. Проверьте конфигурацию."})
			case errors.Is(err, jobs.ErrConfirm) && action == "save":
				kind := "disk"
				if out.Target.Status == target.StatusConfirmation {
					kind = "mirror"
				}
				reply(map[string]string{"confirm": kind})
			case err != nil:
				if errors.Is(err, jobs.ErrSource) {
					reply(map[string]any{"source": out.Source})
					return
				}
				fail(err)
			default:
				if action == "delete" {
					j.record(s.id, "", "Задание", "Подтверждено удаление задания.")
				}
				if action == "save" && d.ConfirmDiskChange {
					j.record(out.ID, "", "Задание", "Подтверждена смена UUID.")
				}
				if action == "save" && d.ConfirmMirrorRisk {
					j.record(out.ID, "", "Задание", "Подтверждено зеркало в непустом каталоге.")
				}
				closeSession()
				reply(struct{}{})
			}
		default:
			http.NotFound(w, r)
		}
	})
}

func editMessage(err error) string {
	var left *target.LeftBehindError
	switch {
	case errors.As(err, &left):
		return "Сохранить задание не удалось. Созданная папка осталась на диске: " + left.Path
	case errors.Is(err, config.ErrConflict):
		return "Файл конфигурации изменён извне. Проверьте его и перезапустите службу."
	case errors.Is(err, jobs.ErrMissing), errors.Is(err, jobs.ErrStale):
		return "Задание изменилось или время редактирования истекло. Откройте форму заново."
	case errors.Is(err, jobs.ErrActive):
		return "Задание выполняется."
	case errors.Is(err, jobs.ErrTransition):
		return "Для перехода на расписание сохраните источник и выберите новый путь. Смена UUID планового задания требует отдельной проверки."
	case errors.Is(err, jobs.ErrUnchanged):
		return "Нет изменений."
	case errors.Is(err, jobs.ErrConfirm):
		return "Требуется подтверждение."
	case errors.Is(err, jobs.ErrTarget):
		return "Проверьте назначение. " + err.Error()
	case errors.Is(err, context.DeadlineExceeded):
		return "Время проверки истекло."
	default:
		return "Операция не выполнена. Проверьте параметры, доступ к источнику и хранилищу."
	}
}

// Offer only direct children of an eligible mounted disk, never a browser-supplied path.
func folders(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	list, err := disks.List(r.Context())
	state, stateErr := target.ReadState()
	if err != nil || stateErr != nil {
		http.Error(w, "Не удалось проверить диск.", 503)
		return
	}
	for _, d := range list.Disks {
		if d.UUID != r.URL.Query().Get("uuid") || d.MountPoint == nil {
			continue
		}
		point := *d.MountPoint
		names := []string{}
		for _, store := range state.Datastores {
			if store.Path == point {
				http.Error(w, "Диск занят PBS.", 409)
				return
			}
		}
		entries, err := os.ReadDir(point)
		if err != nil {
			break
		}
		for _, e := range entries {
			if !e.IsDir() || e.Name() == "lost+found" {
				continue
			}
			path := point + "/" + e.Name()
			safe := target.IsStrictPath(path)
			for _, store := range state.Datastores {
				if target.Intersects(path, store.Path) {
					safe = false
				}
			}
			for _, m := range state.Mounts {
				if m.Point == path || strings.HasPrefix(m.Point, path+"/") {
					safe = false
				}
			}
			if safe {
				names = append(names, e.Name())
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(names)
		return
	}
	http.Error(w, "Диск недоступен.", 409)
}
