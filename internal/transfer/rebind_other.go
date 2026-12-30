//go:build !linux

package transfer

import (
	"context"
	"github.com/drdevilster-wq/backuppanelGO/internal/target"
)

func InspectBinding(context.Context, Binding, *DiskPreview) (DiskPreview, error) {
	return DiskPreview{}, target.ErrUnsupported
}
