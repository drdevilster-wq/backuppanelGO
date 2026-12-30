package jobs

import (
	"context"
	"errors"
	"testing"

	"github.com/drdevilster-wq/backuppanelGO/internal/config"
	"github.com/drdevilster-wq/backuppanelGO/internal/target"
	"github.com/drdevilster-wq/backuppanelGO/internal/transfer"
)

func TestManualHistory(t *testing.T) {
	s, m := fixture()
	ctx := context.Background()
	_, err := s.Create(ctx, example())
	must(t, err)
	_, rev, err := s.Edit(1)
	must(t, err)
	if _, err = s.RunManual(ctx, rev, false); !errors.Is(err, ErrConfirm) {
		t.Fatal(err)
	}
	var result transfer.Result
	var failure error
	run := func(ctx context.Context, req transfer.Request, confirmed bool) (transfer.Result, error) {
		if !confirmed || req.ID != 1 || req.Destination.Path != example().Destination.Path {
			t.Fatal("wrong request")
		}
		must(t, m.c.Validate())
		if _, err := s.RunManual(ctx, rev, true); !errors.Is(err, ErrActive) {
			t.Fatal("duplicate", err)
		}
		if err := s.Delete(ctx, rev, true); !errors.Is(err, ErrActive) {
			t.Fatal("delete during transfer", err)
		}
		return result, failure
	}
	_, err = s.runManual(ctx, rev, true, run)
	must(t, err)
	must(t, m.c.Validate())
	success := m.c.Jobs[0].LastSuccess
	if success == nil || m.c.Jobs[0].LastRuns[0].Result != config.Success {
		t.Fatal("success")
	}
	if _, err = s.RunManual(ctx, rev, true); !errors.Is(err, ErrStale) {
		t.Fatal("stale confirmation")
	}
	for _, tc := range []struct {
		err     error
		reason  config.Reason
		blocked bool
	}{
		{nil, config.SourceEmpty, false}, {target.ErrUnmounted, config.DiskUnmounted, false}, {&transfer.Failure{Code: 23, Phase: "copy"}, "rsync_23", true},
	} {
		_, rev, err = s.Edit(1)
		must(t, err)
		result.Empty = tc.err == nil
		failure = tc.err
		_, err = s.runManual(ctx, rev, true, run)
		if !errors.Is(err, tc.err) {
			t.Fatal(err)
		}
		must(t, m.c.Validate())
		j := m.c.Jobs[0]
		if !j.LastSuccess.Equal(*success) || j.ActiveRun != nil || j.Blocked != tc.blocked || j.LastRuns[0].Reason != tc.reason {
			t.Fatal(j.LastRuns)
		}
	}
	_, rev, err = s.Edit(1)
	must(t, err)
	if _, err = s.RunManual(ctx, rev, true); !errors.Is(err, ErrBlocked) {
		t.Fatal(err)
	}
}
func TestScheduledCannotMirror(t *testing.T) {
	s, _ := fixture()
	ctx := context.Background()
	_, err := s.Create(ctx, scheduled(example()))
	must(t, err)
	_, r, err := s.Edit(1)
	must(t, err)
	if _, err = s.RunManual(ctx, r, true); !errors.Is(err, ErrTransition) {
		t.Fatal(err)
	}
}

func TestPBSPreflightDoesNotCreateUnfinishedCopy(t *testing.T) {
	for _, failure := range []error{target.ErrPBSPreflight, target.ErrPBSConflict} {
		ctx := context.Background()
		s, m := fixture()
		_, err := s.Create(ctx, example())
		must(t, err)
		_, rev, err := s.Edit(1)
		must(t, err)
		_, err = s.runManual(ctx, rev, true, func(context.Context, transfer.Request, bool) (transfer.Result, error) {
			return transfer.Result{}, failure
		})
		j := m.c.Jobs[0]
		if !errors.Is(err, target.ErrPBSConflict) || !j.Blocked || j.LastRuns[0].Reason != "pbs_conflict" || (j.Recovery == nil) != (failure == target.ErrPBSPreflight) {
			t.Fatal(err, j.LastRuns)
		}
		must(t, m.c.Validate())
	}
}

func TestSMBOpenFailure(t *testing.T) {
	result, reason := mirrorFailure(transfer.ErrSMBSource)
	if result != config.Failed || reason != "smb_source_unavailable" || !config.ShouldBlock(result, reason) {
		t.Fatal(result, reason)
	}
}
