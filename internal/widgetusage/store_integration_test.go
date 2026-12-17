package widgetusage

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sk1fy/amocrm-pro/internal/corelifecycle"
	"github.com/sk1fy/amocrm-pro/internal/oauth"
	"github.com/sk1fy/amocrm-pro/internal/platform/cryptox"
	wire "github.com/sk1fy/amocrm-pro/internal/platformlifecycle"
	"github.com/sk1fy/amocrm-pro/internal/testkit"
)

func TestRecordUsageProofIsIdempotentAndQueued(t *testing.T) {
	pool := testkit.Postgres(t)
	testkit.Reset(t, pool)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	keys, err := cryptox.NewKeyRing(map[int][]byte{1: bytes.Repeat([]byte{4}, 32)}, 1)
	if err != nil {
		t.Fatal(err)
	}
	oauthStore := oauth.NewStore(pool, keys)
	oauthStore.SetInstallPolicy(func(context.Context, uuid.UUID) (bool, error) { return true, nil })
	integration, err := oauthStore.EnsureIntegration(ctx, oauth.IntegrationInput{
		Code: "rkrs_compact_fields", ClientID: uuid.NewString(), ClientSecret: "synthetic-usage-secret",
		RedirectURI: "https://core.test/oauth/amocrm/callback", WebhookEvents: []string{},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = pool.Exec(ctx, `INSERT INTO platform_lifecycle_integrations(integration_id,product_code,auto_enroll) VALUES($1,'rkrs_compact_fields',true)`, integration.ID); err != nil {
		t.Fatal(err)
	}
	resultInstall, err := oauthStore.SaveInstallation(ctx, integration, oauth.Account{ID: 777001}, "usage.amocrm.test", oauth.Token{AccessToken: "fixture", RefreshToken: "fixture", ExpiresIn: 3600})
	if err != nil {
		t.Fatal(err)
	}
	installation := resultInstall.ID
	if _, err = pool.Exec(ctx, `INSERT INTO widget_activation_confirmations(installation_id,generation) VALUES($1,1)`, installation); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	event := wire.UsageEvent{
		Generation: 1, AuthorizationSequence: 1, Version: 1, EventID: uuid.New(), Account: "777001", Integration: integration.ID,
		Installation: installation, Product: "rkrs_compact_fields", Feature: wire.FeatureCompactApplied,
		AppliedAt: now, ObservedAt: now, Source: "widget",
	}
	store := NewStore(pool)
	answers := make(chan error, 8)
	for range 8 {
		go func() { _, err := store.Record(ctx, event); answers <- err }()
	}
	for range 8 {
		if err := <-answers; err != nil {
			t.Fatal(err)
		}
	}
	result, err := store.Record(ctx, event)
	if err != nil || result.State != "recorded" || result.EventID != event.EventID {
		t.Fatalf("record usage = %+v, %v", result, err)
	}
	var jobs int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM jobs WHERE resource_type='platform_usage' AND resource_id=$1`,
		event.EventID.String()).Scan(&jobs); err != nil || jobs != 1 {
		t.Fatalf("usage jobs = %d, %v", jobs, err)
	}
	// Same event id replay is idempotent and does not add another job.
	replay, err := store.Record(ctx, event)
	if err != nil || replay.EventID != event.EventID {
		t.Fatalf("replay = %+v, %v", replay, err)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM jobs WHERE resource_type='platform_usage'`).Scan(&jobs); err != nil || jobs != 1 {
		t.Fatalf("replay jobs = %d, %v", jobs, err)
	}
	// Same natural identity with another event id is also deduplicated.
	duplicate := event
	duplicate.EventID = uuid.New()
	duplicate.ObservedAt = now.Add(time.Second)
	if now.Hour() != 23 {
		duplicate.AppliedAt = now.Add(time.Millisecond)
	}
	dupResult, err := store.Record(ctx, duplicate)
	if err != nil || dupResult.EventID != event.EventID {
		t.Fatalf("natural duplicate = %+v, %v", dupResult, err)
	}
	if _, err = store.Record(ctx, duplicate); err != nil {
		t.Fatal(err)
	}
	moved := duplicate
	moved.AppliedAt = now.Add(24 * time.Hour)
	moved.ObservedAt = moved.AppliedAt
	if _, err = store.Record(ctx, moved); !errors.Is(err, ErrInvalid) {
		t.Fatalf("rebound daily duplicate: %v", err)
	}
	var rows int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM widget_feature_usage WHERE installation_id=$1`, installation).Scan(&rows); err != nil || rows != 1 {
		t.Fatalf("usage rows = %d, %v", rows, err)
	}
	// Conflicting event id payload is rejected.
	conflict := event
	conflict.AppliedAt = event.AppliedAt.Add(time.Millisecond)
	conflict.ObservedAt = now.Add(time.Second)
	if _, err := store.Record(ctx, conflict); !errors.Is(err, ErrInvalid) {
		t.Fatalf("conflict error = %v", err)
	}
	stale := event
	stale.EventID = uuid.New()
	stale.AuthorizationSequence = 2
	if _, err := store.Record(ctx, stale); !errors.Is(err, ErrInvalid) {
		t.Fatalf("wrong revision: %v", err)
	}
	body, err := store.Body(ctx, event.EventID, installation)
	if err != nil || len(body) == 0 || bytes.Contains(body, []byte("synthetic-usage-secret")) {
		t.Fatalf("stored body invalid: %q, %v", body, err)
	}
	// A rollout gap can leave a terminal job. Scoped replay must not
	// duplicate pending or already acknowledged work.
	delivery := corelifecycle.NewStore(pool)
	if err := delivery.ReplayUsage(ctx, uuid.New(), event.EventID); err == nil {
		t.Fatal("cross-installation replay")
	}
	for _, want := range []int{1, 2, 2} {
		if err := delivery.ReplayUsage(ctx, installation, event.EventID); err != nil {
			t.Fatal(err)
		}
		if err = pool.QueryRow(ctx, `SELECT count(*) FROM jobs WHERE resource_type='platform_usage'`).Scan(&jobs); err != nil || jobs != want {
			t.Fatalf("replay jobs %d expected %d: %v", jobs, want, err)
		}
		if want == 1 {
			if _, err = pool.Exec(ctx, `UPDATE jobs SET status='failed',finished_at=now() WHERE resource_type='platform_usage'`); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := store.MarkDelivered(ctx, event.EventID); err != nil {
		t.Fatal(err)
	}
	var delivered bool
	if err := pool.QueryRow(ctx, `SELECT delivered_at IS NOT NULL FROM widget_feature_usage WHERE event_id=$1`, event.EventID).Scan(&delivered); err != nil || !delivered {
		t.Fatalf("delivered = %v, %v", delivered, err)
	}
}

func TestDecodeUsageEventRejectsUnconfirmedSignals(t *testing.T) {
	now := time.Now().UTC()
	base := wire.UsageEvent{
		Generation: 1, AuthorizationSequence: 1, Version: 1, EventID: uuid.New(), Account: "777001", Integration: uuid.New(),
		Installation: uuid.New(), Product: "rkrs_compact_fields", Feature: wire.FeatureCompactApplied,
		AppliedAt: now, ObservedAt: now, Source: "widget",
	}
	validRaw, _ := jsonMarshal(base)
	if _, err := wire.DecodeUsageEvent(validRaw); err != nil {
		t.Fatal(err)
	}
	for _, mutate := range []func(*wire.UsageEvent){
		func(e *wire.UsageEvent) { e.Feature = "connection_checked" },
		func(e *wire.UsageEvent) { e.Product = "rkrs_client_avatar" },
		func(e *wire.UsageEvent) { e.Source = "oauth" },
		func(e *wire.UsageEvent) { e.ObservedAt = e.AppliedAt.Add(-time.Second) },
		func(e *wire.UsageEvent) { e.AppliedAt = time.Time{} },
	} {
		event := base
		mutate(&event)
		raw, _ := jsonMarshal(event)
		if _, err := wire.DecodeUsageEvent(raw); err == nil {
			t.Fatalf("accepted invalid usage event: %+v", event)
		}
	}
}

func jsonMarshal(value any) ([]byte, error) {
	return json.Marshal(value)
}
