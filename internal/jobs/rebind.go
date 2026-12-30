package jobs

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"reflect"
	"strings"

	"github.com/drdevilster-wq/backuppanelGO/internal/config"
	"github.com/drdevilster-wq/backuppanelGO/internal/target"
	"github.com/drdevilster-wq/backuppanelGO/internal/transfer"
)

var ErrBindingSave = errors.New("could not persist binding")

// Bind the confirmation to the full revision without exposing a password
// digest. Restarting the process also invalidates outstanding previews.
var bindingKey = func() [32]byte {
	var key [32]byte
	if _, err := rand.Read(key[:]); err != nil {
		panic(err)
	}
	return key
}()

type BindingPlan struct {
	Revision string `json:"revision"`

	JobID   uint64               `json:"job_id"`
	Path    string               `json:"path"`
	Mode    config.Mode          `json:"mode"`
	OldUUID string               `json:"old_uuid"`
	NewUUID string               `json:"new_uuid"`
	Disk    transfer.DiskPreview `json:"disk"`
}

func revisionTag(j config.Job) (string, error) {
	mac := hmac.New(sha256.New, bindingKey[:])
	if err := json.NewEncoder(mac).Encode(j); err != nil {
		return "", err
	}
	return hex.EncodeToString(mac.Sum(nil)), nil
}

func bindingReason(reason config.Reason) bool {
	return reason == "uuid_mismatch" || reason == "target_missing" || reason == "generation_layout" || reason == "pbs_conflict"
}

func diskBlock(j config.Job) bool {
	if !j.Blocked || j.Recovery != nil || len(j.LastRuns) == 0 {
		return false
	}
	r := j.LastRuns[0]
	return r.Result == config.Failed && bindingReason(r.Reason)
}

type bindingCheck func(context.Context, transfer.Binding, *transfer.DiskPreview) (transfer.DiskPreview, error)

func (s *Service) Binding(ctx context.Context, id uint64, confirmed *BindingPlan) (BindingPlan, error) {
	return s.binding(ctx, id, confirmed, target.MountedUUID, transfer.InspectBinding)
}

func (s *Service) binding(ctx context.Context, id uint64, confirmed *BindingPlan, discover func(context.Context, string) (string, error), check bindingCheck) (BindingPlan, error) {
	var p BindingPlan
	if confirmed != nil {
		s.writes.Lock()
		defer s.writes.Unlock()
		if _, busy := s.reservations.LoadOrStore(id, "binding"); busy {
			return p, ErrActive
		}
		defer s.reservations.Delete(id)
	}
	c, err := s.store.Snapshot()
	if err != nil {
		return p, err
	}
	i, err := find(c, id)
	if err != nil {
		return p, err
	}
	j := c.Jobs[i]
	if j.ActiveRun != nil {
		return p, ErrActive
	}
	if j.Recovery != nil || j.Blocked && !diskBlock(j) {
		return p, ErrBlocked
	}
	uuid, err := discover(ctx, j.Destination.Path)
	if err != nil {
		return p, err
	}
	if strings.EqualFold(uuid, j.Destination.UUID) {
		if !j.Blocked {
			return p, ErrUnchanged
		}
		uuid = j.Destination.UUID
	}
	tag, err := revisionTag(j)
	if err != nil {
		return p, err
	}
	p = BindingPlan{Revision: tag, JobID: id, Path: j.Destination.Path, Mode: j.Mode, OldUUID: j.Destination.UUID, NewUUID: uuid}
	b := transfer.Binding{ID: id, Destination: request(c, j), OldUUID: p.OldUUID, Scheduled: j.Mode == config.Scheduled, HasSuccess: j.LastSuccess != nil}
	b.Destination.UUID = uuid
	c.Jobs[i].Destination.UUID = uuid
	c.Jobs[i].Blocked = false
	if err = c.Validate(); err != nil {
		return p, ErrTarget
	}
	var disk *transfer.DiskPreview
	if confirmed != nil {
		p.Disk = confirmed.Disk
		if !reflect.DeepEqual(p, *confirmed) {
			return p, ErrStale
		}
		disk = &confirmed.Disk
	}
	p.Disk, err = check(ctx, b, disk)
	if err != nil || confirmed == nil {
		return p, err
	}
	if !reflect.DeepEqual(p, *confirmed) {
		return p, ErrStale
	}
	err = s.store.Update(func(latest *config.Config) error {
		index, err := (Revision{job: j}).current(*latest)
		if err != nil {
			return err
		}
		latest.Jobs[index].Destination.UUID = uuid
		latest.Jobs[index].Blocked = false
		if j.Blocked && latest.Jobs[index].AutomaticEnabled() {
			activateSchedule(&latest.Jobs[index])
		}
		return nil
	})
	if err != nil {
		return p, errors.Join(ErrBindingSave, err)
	}
	return p, nil
}
