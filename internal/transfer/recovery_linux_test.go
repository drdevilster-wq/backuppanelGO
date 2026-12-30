package transfer

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/drdevilster-wq/backuppanelGO/internal/config"
	"github.com/drdevilster-wq/backuppanelGO/internal/target"
	"os"
	"testing"
	"time"
)

func TestRecoverGeneration(t *testing.T) {
	for _, mode := range []string{"resume", "skip", "published", "removed", "ambiguous", "empty"} {
		t.Run(mode, func(t *testing.T) {
			ctx := context.Background()
			base, from := t.TempDir()+"/", t.TempDir()+"/"
			root := directory(t, base)
			const old = "2026-01-01_0100"
			const last = "2026-01-01_0200"
			const name = "2026-01-01_0300"
			const stage = name + ".incomplete"
			for _, dir := range []string{old, last, stage} {
				must(t, os.Mkdir(base+dir, 0700))
			}
			must(t, os.WriteFile(base+last+"/file", []byte("previous"), 0600))
			must(t, os.Link(base+last+"/file", base+stage+"/file"))
			must(t, os.WriteFile(base+stage+"/gone", []byte("obsolete"), 0600))
			r := RecoveryRequest{Request: Request{ID: 1, Destination: target.Request{UUID: "u"}}, Run: config.ActiveRun{Run: config.Run{ID: "test"}, Phase: config.Copying, Target: name}, HasSuccess: true}
			m := marker{Version: 1, Job: 1, UUID: "u", Attempt: "test", Pending: name, Phase: "copying", Generations: []string{old, last}}
			if mode == "published" || mode == "removed" {
				must(t, os.Rename(base+stage, base+name))
				m.Phase = "publishing"
				r.Run.Phase = config.Publishing
				if mode == "removed" {
					must(t, os.Remove(base+old))
					m.Phase = "rotating"
					r.Run.Phase = config.Rotating
					m.Generations = append(m.Generations, name)
				}
			}
			raw, err := json.Marshal(m)
			must(t, err)
			must(t, os.WriteFile(base+markerName, raw, 0600))
			verify := func() error { return nil }
			if mode == "ambiguous" {
				r.Run.ID = "other"
				if _, _, err := reconcile(root, r, verify); err == nil {
					t.Fatal("wrong attempt")
				}
				r.Run.ID = "test"
				r.Destination.UUID = "other"
				if _, _, err := reconcile(root, r, verify); err == nil {
					t.Fatal("wrong UUID")
				}
				r.Destination.UUID = "u"
				must(t, os.Symlink(base+last, base+"unknown"))
				if _, _, err := reconcile(root, r, verify); err == nil {
					t.Fatal("unknown symlink")
				}
				return
			}
			g, p, err := reconcile(root, r, verify)
			must(t, err)
			opt := GenerationOptions{At: time.Date(2026, 1, 1, 3, 0, 0, 0, time.UTC), Attempt: "test", Record: func(phase config.Phase, _ string) error { r.Run.Phase = phase; return nil }}
			if mode == "skip" {
				_, err = g.resolve(ctx, p, "skip", opt, nil)
				must(t, err)
				if _, err = os.Stat(base + stage); !os.IsNotExist(err) {
					t.Fatal("stage retained")
				}
				_, err = os.Stat(base + old)
				must(t, err)
			} else if mode == "removed" {
				if p.Kind != "finalize" {
					t.Fatal(p)
				}
				_, err = g.resolve(ctx, p, "finalize", opt, nil)
				must(t, err)
			} else {
				if mode != "published" {
					if mode != "empty" {
						must(t, os.WriteFile(base+last+"/shared", []byte("unmodified"), 0600))
						must(t, os.Link(base+last+"/shared", base+stage+"/shared"))
						must(t, os.WriteFile(from+"shared", []byte("unmodified"), 0600))
						stamp := time.Unix(1760000000, 0)
						must(t, os.Chtimes(from+"shared", stamp, stamp))
						must(t, os.Chtimes(base+last+"/shared", stamp, stamp))
						must(t, os.WriteFile(from+"file", []byte("changed"), 0600))
					}
					_, err = g.resolve(ctx, p, "resume", opt, func(run func(endpoint) error) error {
						return run(endpoint{path: "/proc/self/fd/3/", local: directory(t, from)})
					})
					if mode == "empty" {
						if !errors.Is(err, ErrEmptyResume) {
							t.Fatal(err)
						}
						_, err = os.Stat(base + stage + "/gone")
						must(t, err)
						return
					}
					if !errors.Is(err, ErrAwaitRotation) {
						t.Fatal(err)
					}
					if _, err = os.Stat(base + name + "/gone"); !os.IsNotExist(err) {
						t.Fatal("obsolete file")
					}
					before, err := os.Stat(base + last + "/shared")
					must(t, err)
					after, err := os.Stat(base + name + "/shared")
					must(t, err)
					if !os.SameFile(before, after) {
						t.Fatal("unchanged file not linked")
					}
					data, err := os.ReadFile(base + name + "/file")
					must(t, err)
					if string(data) != "changed" {
						t.Fatal("wrong version")
					}
					g, p, err = reconcile(root, r, verify)
					must(t, err)
				}
				if p.Kind != "rotate" || p.Oldest != old {
					t.Fatal(p)
				}
				_, err = os.Stat(base + old)
				must(t, err)
				_, err = g.resolve(ctx, p, "rotate", opt, nil)
				must(t, err)
				if _, err = os.Stat(base + old); !os.IsNotExist(err) {
					t.Fatal("rotation failed")
				}
				_, p, err = reconcile(root, r, verify)
				must(t, err)
				if p.Kind != "finalize" {
					t.Fatal("repeat deletion")
				}
			}
			data, err := os.ReadFile(base + last + "/file")
			must(t, err)
			if string(data) != "previous" {
				t.Fatal("published version changed")
			}
		})
	}
}
