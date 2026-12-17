package platformlifecycle

import (
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
)

const UsagePath = "/internal/platform/v1/widget-usage"

const (
	UsageProductCompactFields = "rkrs_compact_fields"
	UsageProductClientAvatar  = "rkrs_client_avatar"
	FeatureCompactApplied     = "compact_fields_applied"
	FeatureAvatarApplied      = "client_avatar_applied"
)

func ValidUsageFeature(product, feature string) bool {
	switch product {
	case UsageProductCompactFields:
		return feature == FeatureCompactApplied
	case UsageProductClientAvatar:
		return feature == FeatureAvatarApplied
	}
	return false
}

// UsageEvent is the durable Core-to-Platform proof that a FREE widget applied
// its user-visible function. Connection checks, tab opens and OAuth events are
// intentionally not valid usage signals.
type UsageEvent struct {
	Version               int       `json:"schema_version"`
	EventID               uuid.UUID `json:"event_id"`
	Account               string    `json:"amo_account_id"`
	Integration           uuid.UUID `json:"integration_id"`
	Installation          uuid.UUID `json:"installation_id"`
	Generation            int64     `json:"generation"`
	AuthorizationSequence int64     `json:"authorization_sequence"`
	Product               string    `json:"product_code"`
	Feature               string    `json:"feature"`
	AppliedAt             time.Time `json:"applied_at"`
	ObservedAt            time.Time `json:"observed_at"`
	Source                string    `json:"source"`
}

func DecodeUsageEvent(raw []byte) (UsageEvent, error) {
	var event UsageEvent
	if err := Decode(raw, &event); err != nil {
		return event, err
	}
	if _, err := AccountID(event.Account); err != nil {
		return event, err
	}
	if event.Version != 1 || event.EventID == uuid.Nil || event.Integration == uuid.Nil ||
		event.Generation < 1 || event.AuthorizationSequence < event.Generation || event.AuthorizationSequence > MaxPosition ||
		event.Installation == uuid.Nil || event.AppliedAt.IsZero() || event.ObservedAt.IsZero() ||
		event.Source != "widget" || !ValidUsageFeature(event.Product, event.Feature) ||
		event.ObservedAt.Before(event.AppliedAt) || event.ObservedAt.Sub(event.AppliedAt) > 24*time.Hour {
		return event, errors.New("invalid widget usage event")
	}
	if len(event.Product) > 64 || strings.ContainsRune(event.Product, 0) {
		return event, errors.New("invalid widget usage product")
	}
	return event, nil
}
