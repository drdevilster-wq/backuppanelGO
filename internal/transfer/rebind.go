package transfer

import "github.com/drdevilster-wq/backuppanelGO/internal/target"

type Binding struct {
	ID                    uint64
	Destination           target.Request
	Scheduled, HasSuccess bool
	OldUUID               string
}

type DiskPreview struct {
	Generations []string `json:"generations"`
	Stamp       string   `json:"stamp"`
}
