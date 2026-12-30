package jobs

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/drdevilster-wq/backuppanelGO/internal/config"
	"github.com/drdevilster-wq/backuppanelGO/internal/target"
	"github.com/drdevilster-wq/backuppanelGO/internal/transfer"
)

func TestBinding(t *testing.T) {
	for _, d := range []Draft{example(), scheduled(example())} {
		t.Run(string(d.Mode), func(t *testing.T) {
			s, m := fixture()
			ctx := context.Background()
			_, err := s.Create(ctx, d)
			must(t, err)
			other := example()
			other.Destination.Path = "/mnt/test/other"
			_, err = s.Create(ctx, other)
			must(t, err)
			_, rev, err := s.Edit(1)
			must(t, err)
			if d.Mode == config.Scheduled {
				at := time.Now().UTC().Add(-time.Minute)
				_, err = s.runGeneration(ctx, rev, &at, nil, func(context.Context, transfer.Request, transfer.GenerationOptions) (transfer.Result, error) {
					return transfer.Result{}, target.ErrUUIDChanged
				})
			} else {
				_, err = s.runManual(ctx, rev, true, func(context.Context, transfer.Request, bool) (transfer.Result, error) {
					return transfer.Result{}, target.ErrUUIDChanged
				})
			}
			if !errors.Is(err, target.ErrUUIDChanged) || !diskBlock(m.c.Jobs[0]) {
				t.Fatal("not a disk block", err)
			}
			before, err := m.Snapshot()
			must(t, err)
			const replacement = "abcdef00-1234-5678-abcd-000000000002"
			uuid := replacement
			discover := func(context.Context, string) (string, error) { return uuid, nil }
			check := func(_ context.Context, b transfer.Binding, p *transfer.DiskPreview) (transfer.DiskPreview, error) {
				if b.ID != 1 || b.Destination.UUID != uuid || b.OldUUID != d.Destination.UUID || b.Scheduled != (d.Mode == config.Scheduled) || len(b.Destination.OtherJobs) != 1 {
					t.Fatal("wrong binding")
				}
				if p != nil && m.fail == nil {
					_, r, e := s.Edit(1)
					must(t, e)
					if d.Mode == config.Manual {
						_, e = s.RunManual(ctx, r, true)
					} else {
						empty := ""
						_, e = s.RunGeneration(ctx, r, nil, &empty)
					}
					if !errors.Is(e, ErrActive) {
						t.Fatal(e)
					}
				}
				return transfer.DiskPreview{Stamp: "checked"}, nil
			}
			plan, err := s.binding(ctx, 1, nil, discover, check)
			must(t, err)
			uuid = "abcdef00-1234-5678-abcd-000000000003"
			if _, err = s.binding(ctx, 1, &plan, discover, check); !errors.Is(err, ErrStale) {
				t.Fatal("stale UUID", err)
			}
			uuid = replacement
			oldName := m.c.Jobs[0].Name
			m.c.Jobs[0].Name = "changed"
			if _, err = s.binding(ctx, 1, &plan, discover, check); !errors.Is(err, ErrStale) {
				t.Fatal("accepted changed job", err)
			}
			m.c.Jobs[0].Name = oldName
			if !reflect.DeepEqual(before, m.c) {
				t.Fatal("preview changed config")
			}
			m.fail = errors.New("store failure")
			if _, err = s.binding(ctx, 1, &plan, discover, check); !errors.Is(err, ErrBindingSave) {
				t.Fatal(err)
			}
			m.fail = nil
			_, err = s.binding(ctx, 1, &plan, discover, check)
			must(t, err)
			before.Jobs[0].Destination.UUID = uuid
			before.Jobs[0].Blocked = false
			if d.Mode == config.Scheduled {
				if m.c.Jobs[0].ScheduleSince == nil {
					t.Fatal("missing activation time")
				}
				before.Jobs[0].ScheduleSince = m.c.Jobs[0].ScheduleSince
			}
			if !reflect.DeepEqual(before, m.c) {
				t.Fatal("unrelated changes")
			}
			must(t, m.c.Validate())
			if _, err = s.binding(ctx, 1, &plan, discover, check); !errors.Is(err, ErrUnchanged) {
				t.Fatal(err)
			}
		})
	}
}

func TestNoRebindDuringRecovery(t *testing.T) {
	s, m := fixture()
	ctx := context.Background()
	_, err := s.Create(ctx, example())
	must(t, err)
	_, rev, err := s.Edit(1)
	must(t, err)
	_, err = s.runManual(ctx, rev, true, func(context.Context, transfer.Request, bool) (transfer.Result, error) {
		if _, e := s.Binding(ctx, 1, nil); !errors.Is(e, ErrActive) {
			t.Fatal(e)
		}
		return transfer.Result{}, context.Canceled
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if _, err = s.Binding(ctx, 1, nil); !errors.Is(err, ErrBlocked) || m.c.Jobs[0].Recovery == nil {
		t.Fatal(err)
	}
}
