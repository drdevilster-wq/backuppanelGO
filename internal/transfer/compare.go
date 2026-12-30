package transfer

import (
	"context"
	"errors"
	"strconv"
	"unicode/utf8"

	"github.com/drdevilster-wq/backuppanelGO/internal/source"
)

var ErrNoGeneration = errors.New("no published generation")

type FileGroup struct {
	Count uint64   `json:"count"`
	Names []string `json:"names,omitempty"`
}

func (g *FileGroup) add(name string) {
	g.Count++
	if len(g.Names) < 100 {
		if !utf8.ValidString(name) {
			name = strconv.Quote(name)
		}
		g.Names = append(g.Names, name)
	}
}

type Comparison struct {
	Generation string    `json:"generation,omitempty"`
	Equal      FileGroup `json:"equal"`
	Changed    FileGroup `json:"changed"`
	SourceOnly FileGroup `json:"source_only"`
	BackupOnly FileGroup `json:"backup_only"`
}

func (e *Engine) Compare(ctx context.Context, r Request, scheduled, hasSuccess bool) (Comparison, error) {
	if r.ID == 0 {
		return Comparison{}, errors.New("missing job ID")
	}
	if _, busy := e.active.LoadOrStore(r.ID, true); busy {
		return Comparison{}, ErrBusy
	}
	defer e.active.Delete(r.ID)
	provider, err := source.New(r.Source)
	if err != nil {
		return Comparison{}, err
	}
	if err = provider.Validate(); err != nil {
		return Comparison{}, err
	}
	return compareSource(ctx, r, scheduled, hasSuccess)
}
