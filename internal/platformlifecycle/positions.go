package platformlifecycle

import "github.com/google/uuid"

const PositionsPath = "/internal/platform/v1/widget-positions"
const PositionBatch = 32

// Only identifiers and journal positions cross the reconciliation boundary.
type Position struct {
	Installation          uuid.UUID     `json:"installation"`
	Sequence              int64         `json:"sequence"`
	Generation            int64         `json:"generation"`
	AuthorizationSequence int64         `json:"auth_seq"`
	Authorization         Authorization `json:"authorization"`
	Last                  uuid.UUID     `json:"last"`
	Pending               bool          `json:"pending"`
}

const InventoryPath = "/internal/platform/v1/widget-inventory"
const InventoryBatch = 128
