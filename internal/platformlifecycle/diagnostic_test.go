package platformlifecycle

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestDecodeDiagnosticEventValidatesTechnicalFacts(t *testing.T) {
	received := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	check := uuid.New()
	event := DiagnosticEvent{
		Version: 1, ID: uuid.New(), Account: "42", Integration: uuid.New(), Installation: uuid.New(),
		Generation: 1, Kind: DiagnosticDisconnectReceived, OccurredAt: received,
		ReceivedAt: &received, CheckID: &check, HookReason: HookReasonMissing,
		Evidence: Evidence{Source: "core_disconnect", ID: uuid.New()},
	}
	raw, err := json.Marshal(event)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := DecodeDiagnosticEvent(raw)
	if err != nil || decoded.ID != event.ID || decoded.Kind != event.Kind || decoded.CheckID == nil || *decoded.CheckID != check {
		t.Fatalf("diagnostic decode = %+v, %v", decoded, err)
	}
	for _, mutate := range []func(*DiagnosticEvent){
		func(e *DiagnosticEvent) { e.Kind = "installed" },
		func(e *DiagnosticEvent) { e.Reason = string([]byte{0}) },
		func(e *DiagnosticEvent) { e.CheckID = &uuid.Nil },
		func(e *DiagnosticEvent) { e.HookReason = "untrusted" },
		func(e *DiagnosticEvent) { e.ReceivedAt = new(received.Add(time.Hour)) },
	} {
		bad := event
		mutate(&bad)
		raw, _ := json.Marshal(bad)
		if _, err := DecodeDiagnosticEvent(raw); err == nil {
			t.Fatal("accepted invalid diagnostic event")
		}
	}
}
