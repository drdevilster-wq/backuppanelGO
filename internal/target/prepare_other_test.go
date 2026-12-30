//go:build !linux

package target

import (
	"context"
	"errors"
	"testing"
)

// On every system but Linux the public call must refuse with ErrUnsupported
// before anything is read: lsblk is not even looked for, which the error
// text proves, because a missing lsblk would be reported instead. Nothing
// can be made safe here, so nothing is made.
func TestPrepareRefusesBeforeLsblk(t *testing.T) {
	req := PrepareRequest{Mode: ModeCreateNew, Request: Request{Path: "/mnt/x/y", UUID: "u"}}
	result, err := Prepare(context.Background(), req)
	if !errors.Is(err, ErrUnsupported) {
		t.Fatalf("Prepare error = %v, want ErrUnsupported (result %+v)", err, result)
	}
	if result.Status != "" || result.Path != "" || result.Created || result.Probe != nil || len(result.Reasons) != 0 {
		t.Errorf("result = %+v; want nothing reported", result)
	}
	// The same holds before the mode, the shape of the path and the UUID are
	// looked at: an unknown mode is not reported as a refusal here.
	relative, forced := req, req
	relative.Path, forced.Mode = "relative", "force"
	for _, other := range []PrepareRequest{relative, forced} {
		if _, err := Prepare(context.Background(), other); !errors.Is(err, ErrUnsupported) {
			t.Errorf("Prepare(%+v) error = %v, want ErrUnsupported", other.Request, err)
		}
	}
	// Only the context check comes first.
	if _, err := Prepare(nil, req); err == nil {
		t.Fatalf("Prepare(nil) returned no error")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := Prepare(ctx, req); !errors.Is(err, context.Canceled) {
		t.Fatalf("Prepare(cancelled) error = %v, want context.Canceled", err)
	}
}

// The unsupported layer refuses every operation with the same error.
func TestUnsupportedPreparerRefusesEverything(t *testing.T) {
	unsupported := unsupportedPreparer{}
	if err := unsupported.supported(); !errors.Is(err, ErrUnsupported) {
		t.Errorf("supported = %v, want ErrUnsupported", err)
	}
	if _, err := unsupported.read(context.Background()); !errors.Is(err, ErrUnsupported) {
		t.Errorf("read error = %v, want ErrUnsupported", err)
	}
	if _, err := unsupported.openParent("/mnt/test"); !errors.Is(err, ErrUnsupported) {
		t.Errorf("openParent error = %v, want ErrUnsupported", err)
	}
	if err := unsupported.probe().supported(); !errors.Is(err, ErrUnsupported) {
		t.Errorf("the write test of the unsupported layer is supported")
	}
}
