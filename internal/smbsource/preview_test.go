package smbsource

import (
	"context"
	"errors"
	"io/fs"
	"testing"
	"testing/fstest"
)

type previewReader struct {
	fs.ReadDirFile
	calls   int
	failure error
}

func (r *previewReader) ReadDir(n int) ([]fs.DirEntry, error) {
	r.calls++
	if n != 10 || r.calls != 1 {
		panic("preview must request ten records once")
	}
	items, err := r.ReadDirFile.ReadDir(n)
	if r.failure != nil {
		return items, r.failure
	}
	return items, err
}
func TestPreviewLimitAndPartialError(t *testing.T) {
	for _, fail := range []error{nil, fs.ErrPermission} {
		f, err := (fstest.MapFS{".hidden": {}}).Open(".")
		if err != nil {
			t.Fatal(err)
		}
		r := &previewReader{ReadDirFile: f.(fs.ReadDirFile), failure: fail}
		got, err := readPreview(r)
		f.Close()
		if err != fail || r.calls != 1 || (fail != nil && got != nil) || (fail == nil && (len(got) != 1 || got[0].Name != ".hidden")) {
			t.Fatalf("%v %v", got, err)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := PreviewDirectory(ctx, Source{}, ""); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}
