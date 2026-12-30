package transfer

import (
	"context"
	"errors"
	"testing"
)

func TestStats(t *testing.T) {
	for _, bad := range []string{"", "Number of files: 0\n", "Number of files: 2 (dir: 1)\n", "Number of files: 1 (link: 1)\nTotal transferred file size: 2 bytes\n"} {
		if _, err := parseStats(bad); err == nil {
			t.Fatal(bad)
		}
	}
	s, err := parseStats("Number of files: 3 (reg: 1, dir: 1, link: 1)\n...\nTotal transferred file size: 5497558138880 bytes\n")
	if err != nil || s.bytes != 5<<40 || s.files != 1 || s.dirs != 1 {
		t.Fatal(s, err)
	}
}
func TestBusy(t *testing.T) {
	var e Engine
	e.active.Store(uint64(1), true)
	if _, err := e.Copy(context.Background(), Request{ID: 1}); !errors.Is(err, ErrBusy) {
		t.Fatal(err)
	}
}
