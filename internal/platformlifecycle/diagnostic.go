package platformlifecycle

import (
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
)

const DiagnosticsPath = "/internal/platform/v1/core-diagnostics"

// DiagnosticKind records disconnect signals and verification outcomes without
// changing the confirmed installation lifecycle.
type DiagnosticKind string

const (
	DiagnosticDisconnectReceived       DiagnosticKind = "disconnect_received"
	DiagnosticDisconnectReview         DiagnosticKind = "disconnect_review"
	DiagnosticDisconnectAccessRetained DiagnosticKind = "disconnect_access_retained"
	DiagnosticDisconnectOAuthRevoked   DiagnosticKind = "disconnect_oauth_revoked"
	DiagnosticDisconnectSuperseded     DiagnosticKind = "disconnect_superseded"
)

func ValidDiagnosticKind(kind DiagnosticKind) bool {
	switch kind {
	case DiagnosticDisconnectReceived, DiagnosticDisconnectReview,
		DiagnosticDisconnectAccessRetained, DiagnosticDisconnectOAuthRevoked,
		DiagnosticDisconnectSuperseded:
		return true
	}
	return false
}

// DiagnosticEvent is a technical Core-to-Platform fact. It is delivered
// independently of the ordered lifecycle ledger so a disconnect signal or
// check result remains visible before confirmation and across a quick
// reconnect.
type DiagnosticEvent struct {
	Version               int            `json:"schema_version"`
	ID                    uuid.UUID      `json:"event_id"`
	Account               string         `json:"amo_account_id"`
	Integration           uuid.UUID      `json:"integration_id"`
	Installation          uuid.UUID      `json:"installation_id"`
	AuthorizationSequence int64          `json:"authorization_sequence,omitempty"`
	Generation            int64          `json:"generation"`
	Kind                  DiagnosticKind `json:"kind"`
	OccurredAt            time.Time      `json:"occurred_at"`
	ReceivedAt            *time.Time     `json:"received_at,omitempty"`
	CheckID               *uuid.UUID     `json:"check_id,omitempty"`
	HookReason            string         `json:"hook_reason,omitempty"`
	Reason                string         `json:"reason,omitempty"`
	Evidence              Evidence       `json:"evidence"`
}

func DecodeDiagnosticEvent(raw []byte) (DiagnosticEvent, error) {
	var event DiagnosticEvent
	if err := Decode(raw, &event); err != nil {
		return event, err
	}
	if _, err := AccountID(event.Account); err != nil {
		return event, err
	}
	if event.Version != 1 || event.ID == uuid.Nil || event.Integration == uuid.Nil ||
		event.Installation == uuid.Nil || event.Generation < 1 || event.Generation > MaxPosition ||
		event.AuthorizationSequence < 0 || event.AuthorizationSequence > MaxPosition ||
		event.OccurredAt.IsZero() || event.Evidence.ID == uuid.Nil || event.Evidence.Source != "core_disconnect" ||
		!ValidDiagnosticKind(event.Kind) {
		return event, errors.New("invalid diagnostic event")
	}
	if event.ReceivedAt != nil && (event.ReceivedAt.IsZero() || event.OccurredAt.Before(*event.ReceivedAt)) {
		return event, errors.New("invalid diagnostic receipt time")
	}
	if event.CheckID != nil && *event.CheckID == uuid.Nil {
		return event, errors.New("invalid diagnostic check identity")
	}
	if event.HookReason != "" && !ValidHookReason(event.HookReason) {
		return event, errors.New("invalid diagnostic hook reason")
	}
	if len(event.Reason) > 200 || !utf8.ValidString(event.Reason) || strings.ContainsRune(event.Reason, 0) {
		return event, errors.New("invalid diagnostic reason")
	}
	return event, nil
}
