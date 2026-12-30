package smbsource

import (
	"context"
	"io"
	"io/fs"
)

const MaxPreviewEntries = 10

type EntryKind string

const (
	EntryFile  EntryKind = "file"
	EntryDir   EntryKind = "dir"
	EntryLink  EntryKind = "link"
	EntryOther EntryKind = "other"
)

type Entry struct {
	Name string
	Kind EntryKind
}
type Preview struct {
	DirResult
	Entries []Entry
}

// PreviewDirectory checks and lists the source in a single temporary mount.
// A failed read or cleanup never exposes a partial preview.
func PreviewDirectory(ctx context.Context, src Source, subdir string) (Preview, error) {
	var entries []Entry
	result, err := runDirectory(ctx, src, subdir, func(ctx context.Context, root, subdir string) (bool, error) {
		var err error
		entries, err = previewShare(ctx, root, subdir)
		return len(entries) == 0, err
	})
	if err != nil || !result.OK {
		return Preview{DirResult: result}, err
	}
	return Preview{DirResult: result, Entries: entries}, nil
}

// File.ReadDir(n) preserves directory order and skips only "." and "..".
func readPreview(dir fs.ReadDirFile) ([]Entry, error) {
	items, err := dir.ReadDir(MaxPreviewEntries)
	if err != nil && err != io.EOF {
		return nil, err
	}
	entries := make([]Entry, 0, len(items))
	for _, item := range items {
		kind := EntryOther
		switch t := item.Type(); {
		case t.IsRegular():
			kind = EntryFile
		case t.IsDir():
			kind = EntryDir
		case t&fs.ModeSymlink != 0:
			kind = EntryLink
		}
		entries = append(entries, Entry{Name: item.Name(), Kind: kind})
	}
	return entries, nil
}
