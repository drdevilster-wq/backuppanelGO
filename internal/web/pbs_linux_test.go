package web

import (
	"encoding/json"
	"github.com/drdevilster-wq/backuppanelGO/internal/config"
	"github.com/drdevilster-wq/backuppanelGO/internal/jobs"
	"github.com/drdevilster-wq/backuppanelGO/internal/source"
	"net/http/httptest"
	"os"
	"testing"
)

// Opt-in read-only test on the PBS lab host. Never opens a network port.
func TestPBSDiskList(t *testing.T) {
	point := os.Getenv("PANEL_TEST_PBS_POINT")
	if point == "" {
		t.Skip("set PANEL_TEST_PBS_POINT to a mounted PBS disk")
	}
	w := httptest.NewRecorder()
	handler(stub{}).ServeHTTP(w, httptest.NewRequest("GET", "/api/disks", nil))
	var data struct {
		Disks  []diskView
		Locked bool
		Points []string
	}
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &data) != nil || data.Locked {
		t.Fatal(w.Body.String())
	}
	for _, d := range data.Disks {
		if d.MountPoint != nil && *d.MountPoint == point && d.PBS && d.Free != nil {
			t.Logf("PBS %s, free %d, eligible disks %d, free points %d", d.Partition, *d.Free, len(data.Disks), len(data.Points))
			return
		}
	}
	t.Fatal("PBS disk not detected")
}

func TestEditorOnTemporaryStore(t *testing.T) {
	store, err := config.Create(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	err = store.Update(func(c *config.Config) error {
		c.NextJobID = 2
		c.Jobs = []config.Job{{ID: 1, Name: "test", Mode: config.Manual, Source: source.Config{Host: "192.0.2.1", Protocol: source.SSH, SSH: &source.SSHOptions{Login: "alice", Password: "hidden-marker"}, Path: "/srv/test"}, Destination: config.Destination{Path: "/mnt/test/example", UUID: "abcdef00-1234-5678-abcd-000000000001"}, LastRuns: []config.Run{}}}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	h := handler(jobs.New(store))
	q := openTestEditor(t, h, 1)
	stale := openTestEditor(t, h, 1)
	q.Confirm = true
	postEditor(t, h, "delete", q, 200)
	stale.Confirm = true
	postEditor(t, h, "delete", stale, 409)
	c, err := store.Snapshot()
	if err != nil || len(c.Jobs) != 0 {
		t.Fatal("temporary job was not deleted")
	}
}

// Optional live, read-only validation of the protected datastore and a new path.
func TestPBSEditorDestination(t *testing.T) {
	point := os.Getenv("PANEL_TEST_PBS_POINT")
	if point == "" {
		t.Skip("requires lab PBS")
	}
	store, err := config.Create(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	h := handler(jobs.New(store))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/api/disks", nil))
	var data struct{ Disks []diskView }
	if err = json.Unmarshal(w.Body.Bytes(), &data); err != nil {
		t.Fatal(err)
	}
	for _, d := range data.Disks {
		if d.MountPoint == nil || *d.MountPoint != point {
			continue
		}
		q := openTestEditor(t, h, 0)
		q.Draft.Mode = config.Manual
		for _, item := range []struct {
			name string
			safe bool
		}{{"pbs-store", false}, {"preview-folder", true}} {
			q.Draft.Destination = config.Destination{Path: point + "/" + item.name, UUID: d.UUID}
			raw := postEditor(t, h, "target", q, 200)
			var res struct{ Safe bool }
			if json.Unmarshal([]byte(raw), &res) != nil || res.Safe != item.safe {
				t.Fatal(raw)
			}
		}
		if _, err := os.Lstat(point + "/preview-folder"); !os.IsNotExist(err) {
			t.Fatal("expected absent directory")
		}
		postEditor(t, h, "cancel", q, 200)
		return
	}
	t.Fatal("missing test disk")
}
