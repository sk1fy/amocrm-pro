package platformlifecycle

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"
)

func validEvent(kind Kind) Event {
	return Event{
		Version: 1, Account: "42", Integration: uuid.New(), Installation: uuid.New(),
		ID: uuid.New(), Kind: kind, OccurredAt: time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC),
		Generation: 1, Sequence: 1, Evidence: Evidence{Source: "core_oauth", ID: uuid.New()},
	}
}

func TestDecodeEventSupportsOldAndExtendedMessages(t *testing.T) {
	legacy := validEvent(Installed)
	raw, err := json.Marshal(legacy)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := DecodeEvent(raw)
	if err != nil || decoded.Installation != legacy.Installation || decoded.OAuthSource != "" || decoded.ReceivedAt != nil {
		t.Fatalf("old event decode = %+v, %v", decoded, err)
	}

	for _, source := range []string{OAuthSourceState, OAuthSourceFromWidget, OAuthSourcePrivate} {
		event := validEvent(Installed)
		event.OAuthSource = source
		raw, _ = json.Marshal(event)
		decoded, err := DecodeEvent(raw)
		if err != nil || decoded.OAuthSource != source {
			t.Fatalf("source %s decode = %+v, %v", source, decoded, err)
		}
	}
	bad := validEvent(Installed)
	bad.OAuthSource = "untrusted"
	raw, _ = json.Marshal(bad)
	if _, err := DecodeEvent(raw); err == nil {
		t.Fatal("accepted unknown OAuth source")
	}

	received := legacy.OccurredAt.Add(-time.Minute)
	check := uuid.New()
	for _, reason := range []string{HookReasonIntegrationUninstalled, HookReasonLastAdminUserAccessRevoked, HookReasonUnknown, HookReasonMissing} {
		event := validEvent(Uninstalled)
		event.Evidence.Source = "core_uninstall"
		event.ReceivedAt = &received
		event.CheckID = &check
		event.HookReason = reason
		raw, _ = json.Marshal(event)
		decoded, err := DecodeEvent(raw)
		if err != nil || decoded.ReceivedAt == nil || !decoded.ReceivedAt.Equal(received) ||
			decoded.CheckID == nil || *decoded.CheckID != check || decoded.HookReason != reason {
			t.Fatalf("disconnect event %s decode = %+v, %v", reason, decoded, err)
		}
	}
	event := validEvent(Uninstalled)
	event.Evidence.Source = "core_uninstall"
	event.HookReason = "signed_by_attacker"
	raw, _ = json.Marshal(event)
	if _, err := DecodeEvent(raw); err == nil {
		t.Fatal("accepted unknown hook reason")
	}
	event = validEvent(Uninstalled)
	event.Evidence.Source = "core_uninstall"
	late := event.OccurredAt.Add(time.Second)
	event.ReceivedAt = &late
	raw, _ = json.Marshal(event)
	if _, err := DecodeEvent(raw); err == nil {
		t.Fatal("accepted confirmation before receipt")
	}
}

func TestDecodeEventStillRejectsUnknownFields(t *testing.T) {
	event := validEvent(Installed)
	raw, _ := json.Marshal(event)
	raw = append(raw[:len(raw)-1], []byte(`,"unexpected":true}`)...)
	if _, err := DecodeEvent(raw); err == nil {
		t.Fatal("accepted unknown event field")
	}
}

func TestLifecycleDomainOnlyFromOAuth(t *testing.T) {
	event := validEvent(Installed)
	for _, domain := range []string{"fixture-example.amocrm.ru", "fixture-example.kommo.com", "fixture-example.amocrm.com"} {
		event.AccountDomain = domain
		raw, _ := json.Marshal(event)
		decoded, err := DecodeEvent(raw)
		if err != nil || decoded.AccountDomain != domain {
			t.Fatalf("verified domain %q rejected: %v", domain, err)
		}
	}
	for _, domain := range []string{"fixture.amocrm.ru.evil.invalid", "https://fixture.amocrm.ru/", "fixture.amocrm.ru:443",
		"FIXTURE.amocrm.ru", "*.amocrm.com", "fixture.kommo.com/path", "fixture..amocrm.ru"} {
		event.AccountDomain = domain
		raw, _ := json.Marshal(event)
		if _, err := DecodeEvent(raw); err == nil {
			t.Errorf("accepted invalid domain %q", domain)
		}
	}
	event.Kind, event.Evidence.Source, event.AccountDomain = Uninstalled, "core_uninstall", "fixture.amocrm.ru"
	raw, _ := json.Marshal(event)
	if _, err := DecodeEvent(raw); err == nil {
		t.Fatal("accepted an account domain on an uninstall")
	}
}
