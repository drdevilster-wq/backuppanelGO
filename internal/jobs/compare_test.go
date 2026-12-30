package jobs

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/drdevilster-wq/backuppanelGO/internal/transfer"
)

func TestCompareReservation(t *testing.T) {
	s, m := fixture()
	ctx := context.Background()
	_, err := s.Create(ctx, example())
	must(t, err)
	_, rev, err := s.Edit(1)
	must(t, err)
	before, err := m.Snapshot()
	must(t, err)
	_, err = s.compare(ctx, 1, func(ctx context.Context, r transfer.Request, scheduled, success bool) (transfer.Comparison, error) {
		if r.ID != 1 || scheduled || success {
			t.Fatal("wrong request")
		}
		list, e := s.List()
		must(t, e)
		if !list[0].Active || list[0].Status.Phase != "comparing" {
			t.Fatal("disk not busy")
		}
		if _, e = s.Compare(ctx, 1); !errors.Is(e, ErrMeasuring) {
			t.Fatal(e)
		}
		if _, e = s.Measure(ctx, 1); !errors.Is(e, ErrMeasuring) {
			t.Fatal(e)
		}
		if _, e = s.RunManual(ctx, rev, true); !errors.Is(e, ErrActive) {
			t.Fatal(e)
		}
		if e = s.Delete(ctx, rev, true); !errors.Is(e, ErrActive) {
			t.Fatal(e)
		}
		return transfer.Comparison{}, context.Canceled
	})
	if !errors.Is(err, context.Canceled) || !reflect.DeepEqual(before, m.c) {
		t.Fatal(err)
	}
	list, err := s.List()
	must(t, err)
	if list[0].Active {
		t.Fatal("still active")
	}
	must(t, s.Delete(ctx, rev, true))
}
