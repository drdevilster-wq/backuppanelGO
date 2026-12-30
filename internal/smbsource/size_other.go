//go:build !linux

package smbsource

import (
	"context"
	"github.com/drdevilster-wq/backuppanelGO/internal/usage"
)

func Measure(context.Context, Source, string) (usage.Totals, error) {
	return usage.Totals{}, ErrUnsupported
}
