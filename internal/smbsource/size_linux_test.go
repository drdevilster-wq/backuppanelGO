package smbsource

import (
	"context"
	"github.com/drdevilster-wq/backuppanelGO/internal/usage"
	"os"
	"testing"
)

func TestMeasureDirectory(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(dir+"/sub ' dir", 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dir+"/sub ' dir/.hidden", []byte("hello"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(dir, dir+"/loop"); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var totals usage.Totals
	if err = countDirectory(context.Background(), f, &totals); err != nil || totals.Bytes != 5 || totals.Files != 1 || totals.Directories != 1 {
		t.Fatal(err, totals)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if countDirectory(ctx, f, &totals) != context.Canceled {
		t.Fatal("cancellation")
	}
}
