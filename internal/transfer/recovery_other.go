//go:build !linux

package transfer

import "context"

func InspectRecovery(context.Context, RecoveryRequest) (RecoveryPlan, error) {
	return RecoveryPlan{}, ErrLayout
}
func (e *Engine) Recover(context.Context, RecoveryRequest, RecoveryPlan, string, GenerationOptions) (Result, error) {
	return Result{}, ErrLayout
}
