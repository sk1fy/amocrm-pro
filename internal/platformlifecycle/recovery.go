package platformlifecycle

import "github.com/google/uuid"

const (
	GuardedEventsPath = "/internal/platform/v1/widget-recovery/events"
	LegacyCheckPath   = "/internal/platform/v1/widget-recovery/check"
)

type LegacyCheck struct {
	Integration uuid.UUID `json:"integration_id"`
	Account     int64     `json:"account_id"`
	Product     string    `json:"product"`
}
type LegacyDecision struct {
	Allowed bool `json:"allowed"`
}

func RecoveryProduct(product string) bool {
	switch product {
	case "rkrs_compact_fields", "rkrs_client_avatar", "rkrs_dynamic_fields":
		return true
	}
	return false
}
