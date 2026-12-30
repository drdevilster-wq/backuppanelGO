package web

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/drdevilster-wq/backuppanelGO/internal/config"
	"github.com/drdevilster-wq/backuppanelGO/internal/disks"
	"github.com/drdevilster-wq/backuppanelGO/internal/jobs"
	"github.com/drdevilster-wq/backuppanelGO/internal/mount"
	"github.com/drdevilster-wq/backuppanelGO/internal/target"
)

type diskView struct {
	disks.Disk
	Free      *uint64  `json:"free"`
	PBS       bool     `json:"pbs"`
	Busy      bool     `json:"busy"`
	Schedules []string `json:"schedules"`
	IDs       []string `json:"ids"`
}

func diskUsage(d disks.Disk, list []jobs.View, state target.State) diskView {
	v := diskView{Disk: d, Schedules: []string{}, IDs: []string{}}
	if d.MountPoint != nil {
		for _, store := range state.Datastores {
			if target.Intersects(*d.MountPoint, store.Path) {
				v.PBS = true
			}
		}
	}
	for _, j := range list {
		same := strings.EqualFold(j.Destination.UUID, d.UUID)
		if j.Active && (same || d.MountPoint != nil && target.Intersects(*d.MountPoint, j.Destination.Path)) {
			v.Busy = true
		}
		if same && j.Mode == config.Scheduled {
			v.Schedules = append(v.Schedules, j.Name)
			v.IDs = append(v.IDs, strconv.FormatUint(j.ID, 10))
		}
	}
	return v
}

type diskCommand struct {
	UUID    string   `json:"uuid"`
	Name    string   `json:"name"`
	Confirm []string `json:"confirm"`
}

func (v diskView) refusal(action string, cmd diskCommand) string {
	switch {
	case v.InFstab == nil || *v.InFstab:
		return "Управление недоступно. Проверьте fstab."
	case v.PBS:
		return "Диск используется PBS."
	case v.Busy:
		return "Диск занят заданием."
	case (action == "mount") != (v.MountPoint == nil):
		return "Состояние диска изменилось."
	case action == "unmount" && !slices.Equal(v.IDs, cmd.Confirm):
		return "Подтвердите отключение диска с актуальным списком расписаний."
	}
	return ""
}

func diskRoutes(mux *http.ServeMux, service jobList, storage *sync.RWMutex, j *journal) {
	handle := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
		defer cancel()
		var cmd diskCommand
		action := strings.TrimPrefix(r.URL.Path, "/api/disks/")
		if r.Method == "POST" {
			dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 65536))
			dec.DisallowUnknownFields()
			if dec.Decode(&cmd) != nil || cmd.UUID == "" || dec.Decode(new(any)) != io.EOF {
				http.Error(w, "Некорректный запрос.", 400)
				return
			}
		}
		if r.Method == "POST" {
			storage.Lock()
			defer storage.Unlock()
		}
		list, err := service.List()
		if err != nil {
			http.Error(w, "Не удалось проверить задания.", 500)
			return
		}
		var active []string
		for _, j := range list {
			if j.Active {
				active = append(active, j.Destination.Path)
			}
		}
		found, err := disks.List(ctx)
		if err != nil {
			log.Print(err)
			http.Error(w, "Не удалось получить список дисков.", 503)
			return
		}
		state, stateErr := target.ReadState()
		if stateErr != nil {
			log.Print(stateErr)
			message := "Не удалось проверить монтирования и хранилища PBS. Управление отключено."
			if errors.Is(stateErr, target.ErrPBSConfigMissing) {
				message = "Конфигурация хранилищ PBS отсутствует. Завершите настройку Proxmox Backup Server и обновите список дисков."
			}
			if r.Method == "POST" {
				http.Error(w, message, 503)
				return
			}
			found.Warnings = append(found.Warnings, message)
		}
		if r.Method != "POST" {
			rows := make([]diskView, 0, len(found.Disks))
			for _, d := range found.Disks {
				v := diskUsage(d, list, state)
				if d.MountPoint != nil {
					v.Free = freeSpace(*d.MountPoint)
				}
				rows = append(rows, v)
			}
			var points []string
			if stateErr == nil {
				points, err = mount.FreePoints(found, state, active)
				if err != nil {
					found.Warnings = append(found.Warnings, "Не удалось прочитать /mnt.")
				}
			}
			if len(found.Conflicts) > 0 {
				found.Warnings = append(found.Warnings, "Диски с повторяющимися UUID исключены.")
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"disks": rows, "points": points, "warnings": found.Warnings, "locked": stateErr != nil})
			return
		}
		for _, d := range found.Disks {
			if d.UUID != cmd.UUID {
				continue
			}
			if msg := diskUsage(d, list, state).refusal(action, cmd); msg != "" {
				http.Error(w, msg, 409)
				return
			}
			var result mount.Result
			if action == "mount" {
				result, err = mount.Mount(ctx, mount.MountRequest{UUID: d.UUID, Name: cmd.Name, ActivePaths: active})
			} else {
				result, err = mount.Unmount(ctx, mount.UnmountRequest{UUID: d.UUID, ActivePaths: active})
			}
			if err != nil {
				log.Print(err)
				http.Error(w, "Ошибка операции. Проверьте состояние диска и журнал службы.", 500)
				return
			}
			if !result.OK {
				j.record(0, "", "Диски", "Операция отклонена: "+action)
				http.Error(w, strings.Join(result.Reasons, " "), 409)
				return
			}
			if len(cmd.Confirm) > 0 {
				j.record(0, "", "Диски", "Подтверждено отмонтирование диска с расписаниями.")
			}
			w.WriteHeader(http.StatusNoContent)
			return
		}
		http.Error(w, "Диск недоступен.", 409)
	}
	mux.HandleFunc("GET /api/disks", handle)
	mux.HandleFunc("POST /api/disks/mount", handle)
	mux.HandleFunc("POST /api/disks/unmount", handle)
}
