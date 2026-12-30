//go:build !linux

package transfer

import (
	"context"
	"errors"
)

func copySource(context.Context, Request, bool) (Result, error) {
	return Result{}, errors.New("rsync requires Linux")
}

func generate(context.Context, Request, GenerationOptions) (Result, error) {
	return Result{}, errors.New("generation requires Linux")
}
func Oldest(context.Context, Request, bool) (string, error) {
	return "", errors.New("generation requires Linux")
}
