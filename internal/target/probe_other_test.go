//go:build !linux

package target

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// On every system but Linux the public call must refuse with ErrUnsupported
// before anything is read: lsblk is not even looked for, which the error
// text proves, because a missing lsblk would be reported instead.
func TestProbeWriteRefusesBeforeLsblk(t *testing.T) {
	result, err := ProbeWrite(context.Background(), Request{Path: "/mnt/x/y", UUID: "u"})
	if !errors.Is(err, ErrUnsupported) {
		t.Fatalf("ProbeWrite error = %v, want ErrUnsupported (result %+v)", err, result)
	}
	// The same holds before the shape of the path is looked at.
	if _, err := ProbeWrite(context.Background(), Request{Path: "relative", UUID: "u"}); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("ProbeWrite(relative) error = %v, want ErrUnsupported", err)
	}
	// Only the context check comes first.
	if _, err := ProbeWrite(nil, Request{Path: "/mnt/x/y", UUID: "u"}); err == nil {
		t.Fatalf("ProbeWrite(nil) returned no error")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := ProbeWrite(ctx, Request{Path: "/mnt/x/y", UUID: "u"}); !errors.Is(err, context.Canceled) {
		t.Fatalf("ProbeWrite(cancelled) error = %v, want context.Canceled", err)
	}
}

// The unsupported layer refuses every operation with the same error, and a
// probe that uses its random source writes nothing.
func TestUnsupportedProbeRefusesEverything(t *testing.T) {
	unsupported := unsupportedProbe{}
	if err := unsupported.supported(); !errors.Is(err, ErrUnsupported) {
		t.Errorf("supported = %v, want ErrUnsupported", err)
	}
	if _, err := unsupported.openDirectory("/mnt/x/y"); !errors.Is(err, ErrUnsupported) {
		t.Errorf("openDirectory error = %v, want ErrUnsupported", err)
	}
	if err := unsupported.random(nil); !errors.Is(err, ErrUnsupported) {
		t.Errorf("random error = %v, want ErrUnsupported", err)
	}
	// With the unsupported random source the probe refuses before a single
	// byte is written and closes the temporary file exactly once.
	o := newFakeProbeOS()
	src, req := probeStand(t)
	dir, err := o.openDirectory(req.Path)
	if err != nil {
		t.Fatalf("openDirectory: %v", err)
	}
	defer dir.close()
	result, err := probeWrite(req, unsupported, dir, src)
	if err != nil {
		t.Fatalf("probeWrite: %v", err)
	}
	if result.OK || !strings.Contains(strings.Join(result.Reasons, "`n"), ErrUnsupported.Error()) {
		t.Fatalf("result = %+v; want a refusal that names %q", result, ErrUnsupported)
	}
	if o.created != 1 || o.fileClosed != 1 {
		t.Errorf("%d temporary files created, %d closed; want 1, 1", o.created, o.fileClosed)
	}
}
