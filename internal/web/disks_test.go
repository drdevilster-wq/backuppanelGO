package web

import (
	"github.com/drdevilster-wq/backuppanelGO/internal/config"
	"github.com/drdevilster-wq/backuppanelGO/internal/disks"
	"github.com/drdevilster-wq/backuppanelGO/internal/jobs"
	"github.com/drdevilster-wq/backuppanelGO/internal/target"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestDiskUsage(t *testing.T) {
	point := "/mnt/cold"
	managed := false
	d := disks.Disk{UUID: "abc", InFstab: &managed, MountPoint: &point}
	list := []jobs.View{{ID: 7, Name: "test", Mode: config.Scheduled, Destination: config.Destination{UUID: "ABC", Path: point + "/one"}}, {ID: 8, Mode: config.Manual, Destination: config.Destination{UUID: "abc", Path: point + "/two"}}}
	v := diskUsage(d, list, target.State{})
	cmd := diskCommand{Confirm: []string{"7"}}
	if len(v.Schedules) != 1 || v.Schedules[0] != "test" || v.refusal("unmount", diskCommand{}) == "" || v.refusal("unmount", cmd) != "" {
		t.Fatal(v)
	}
	for _, bad := range []diskView{
		diskUsage(d, list, target.State{Datastores: []target.Datastore{{Path: point + "/pbs"}}}),
		diskUsage(d, append(list, jobs.View{Active: true, Destination: config.Destination{Path: point + "/other"}}), target.State{}),
	} {
		if bad.refusal("unmount", cmd) == "" {
			t.Fatal(bad)
		}
	}
	managed = true
	if v.refusal("unmount", cmd) == "" {
		t.Fatal("fstab")
	}
}

func TestDiskRoutes(t *testing.T) {
	h := handler(stub{})
	for _, tc := range []struct {
		method, path string
		code         int
	}{
		{"GET", "/disks", 200}, {"GET", "/static/disks.js", 200}, {"GET", "/api/disks/mount", 405}, {"POST", "/api/disks/unmount", 400}, {"POST", "/api/disks/mount", 400},
	} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(tc.method, tc.path, strings.NewReader(`{"uuid":"x","activePaths":[]}`)))
		if w.Code != tc.code {
			t.Fatal(tc, w.Code)
		}
	}
}
