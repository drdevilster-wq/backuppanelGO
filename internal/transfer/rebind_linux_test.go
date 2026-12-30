package transfer

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"testing"

	"github.com/drdevilster-wq/backuppanelGO/internal/target"
)

func TestBindingMarker(t *testing.T) {
	base := t.TempDir() + "/"
	root := directory(t, base)
	verify := func() error { return nil }
	const first = "2026-01-02_1700"
	const second = "2026-01-03_1700_01"
	b := Binding{ID: 1, OldUUID: "old", Scheduled: true, HasSuccess: true, Destination: target.Request{UUID: "new"}}
	inspect := func(p *DiskPreview) (DiskPreview, error) { return inspectBinding(root, b, p, verify) }
	if _, err := inspect(nil); err == nil {
		t.Fatal("missing generations")
	}
	for _, dir := range []string{first, second} {
		must(t, os.Mkdir(base+dir, 0700))
	}
	m := marker{Job: 1, Version: 1, UUID: "old", Phase: "idle", Generations: []string{first, second}}
	save := func(m marker) []byte {
		raw, err := json.Marshal(m)
		must(t, err)
		must(t, os.WriteFile(base+markerName, raw, 0600))
		return raw
	}
	for _, change := range []func(*marker){
		func(x *marker) { x.Job++ }, func(x *marker) { x.Phase = "rotating" }, func(x *marker) { x.UUID = "unknown" }, func(x *marker) { x.Generations = []string{first} },
	} {
		bad := m
		change(&bad)
		save(bad)
		if _, err := inspect(nil); err == nil {
			t.Fatal("foreign or incomplete marker")
		}
	}
	raw := save(m)
	p, err := inspect(nil)
	must(t, err)
	if len(p.Generations) != 2 || p.Generations[1] != second {
		t.Fatal(p)
	}
	got, err := os.ReadFile(base + markerName)
	must(t, err)
	if !bytes.Equal(raw, got) {
		t.Fatal("preview wrote marker")
	}
	must(t, os.Rename(base+second, base+"temp"))
	must(t, os.Mkdir(base+second, 0700))
	must(t, os.Remove(base+"temp"))
	if _, err = inspect(&p); !errors.Is(err, ErrRotationChanged) {
		t.Fatal("accepted directory replacement", err)
	}
	p, err = inspect(nil)
	must(t, err)
	_, err = inspect(&p)
	must(t, err)
	_, err = inspectRoot(root, Request{ID: 1, Destination: b.Destination}, true, verify)
	must(t, err)
	// A failed config save requires another manual review, not a second rewrite.
	retry, err := inspect(nil)
	must(t, err)
	_, err = inspect(&retry)
	must(t, err)
	if _, err = inspect(&p); !errors.Is(err, ErrRotationChanged) {
		t.Fatal("replayed preview", err)
	}
}
