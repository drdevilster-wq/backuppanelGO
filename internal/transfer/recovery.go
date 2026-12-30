package transfer

import (
	"errors"
	"github.com/drdevilster-wq/backuppanelGO/internal/config"
)

var (
	ErrAwaitRotation = errors.New("manual rotation confirmation required")
	ErrEmptyResume   = errors.New("empty source; unfinished generation retained")
)

type RecoveryPlan struct {
	Attempt string `json:"attempt"`
	Target  string `json:"target"`
	Kind    string `json:"kind"` // mirror, unfinished, discard, rotate, finalize
	Oldest  string `json:"oldest"`
	Stamp   string `json:"stamp"`
}

type RecoveryRequest struct {
	Request
	Run        config.ActiveRun
	HasSuccess bool
}

func (p RecoveryPlan) Allows(action string) bool {
	switch p.Kind {
	case "unfinished", "mirror":
		return action == "resume" || action == "skip"
	case "discard":
		return action == "skip"
	case "rotate", "finalize":
		return action == p.Kind
	}
	return false
}
