//go:build !linux

package transfer

import (
	"context"
	"github.com/drdevilster-wq/backuppanelGO/internal/target"
)

func compareSource(context.Context, Request, bool, bool) (Comparison, error) {
	return Comparison{}, target.ErrUnsupported
}
