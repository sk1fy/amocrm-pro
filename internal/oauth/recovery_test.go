package oauth

import (
	"log/slog"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sk1fy/amocrm-pro/internal/testkit"
)

func TestAbandonedRefreshReconciliation(t *testing.T) {
	pool := testkit.Postgres(t)
	testkit.Reset(t, pool)
	keys := oauthTestKeyRing(t)
	id := oauthTestInstallation(t, pool, keys, -1)
	p := NewTokenProvider(pool, keys, nil)
	exec := func(sql string) {
		t.Helper()
		if _, err := pool.Exec(t.Context(), sql, id); err != nil {
			t.Fatal(err)
		}
	}
	exec("UPDATE integrations SET code='rkrs_compact_fields' WHERE id=(SELECT integration_id FROM installations WHERE id=$1)")
	exec("UPDATE oauth_credentials SET lease_token=gen_random_uuid(),lease_until=now() WHERE installation_id=$1")
	for _, state := range []string{"active", "reauth_required", "reauth_required"} {
		if state != "active" {
			exec("UPDATE oauth_credentials SET lease_until=now()-interval '1 hour' WHERE installation_id=$1")
		}
		prev, err := p.observeAbandoned(t.Context(), nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := p.observeAbandoned(t.Context(), prev); err != nil {
			t.Fatal(err)
		}
		assertOAuthInstallationStatus(t, pool, id, state)
	}
	var count int
	if err := pool.QueryRow(t.Context(), "SELECT count(*) FROM audit_log WHERE installation_id=$1 AND action='oauth.refresh_abandoned'", id).Scan(&count); err != nil || count != 1 {
		t.Fatalf("audit %d, %v", count, err)
	}
}

func TestRecoveryLetsOtherProviderFinish(t *testing.T) {
	pool := testkit.Postgres(t)
	testkit.Reset(t, pool)
	keys := oauthTestKeyRing(t)
	id := oauthTestInstallation(t, pool, keys, -1)
	worker, api := NewTokenProvider(pool, keys, nil), NewTokenProvider(pool, keys, nil)
	ctx := t.Context()
	lease := uuid.New()
	if _, err := pool.Exec(ctx, "UPDATE integrations SET code='rkrs_compact_fields' WHERE id=(SELECT integration_id FROM installations WHERE id=$1)", id); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, "UPDATE oauth_credentials SET lease_token=$2,lease_until=now()-interval '1 hour' WHERE installation_id=$1", id, lease); err != nil {
		t.Fatal(err)
	}
	api.rememberPending(id, pendingRotation{expiresAt: time.Now().Add(time.Hour), observedVersion: 1, leaseToken: lease, token: Token{AccessToken: "rotated", RefreshToken: "new", ExpiresIn: 3600}})
	prev, err := worker.observeAbandoned(ctx, nil)
	if err != nil || prev[id] != lease {
		t.Fatal("missing abandoned lease", err)
	}
	api.retryPending(ctx, slog.New(slog.DiscardHandler))
	if _, err = worker.observeAbandoned(ctx, prev); err != nil {
		t.Fatal(err)
	}
	assertOAuthInstallationStatus(t, pool, id, "active")
	access, err := api.Token(ctx, id)
	if err != nil || access.Value != "rotated" {
		t.Fatal("missing recovered token", err)
	}
}

func TestLateRotationAfterWorkerDecision(t *testing.T) {
	for _, mode := range []string{"late", "expired", "disabled", "replaced"} {
		t.Run(mode, func(t *testing.T) {
			pool := testkit.Postgres(t)
			testkit.Reset(t, pool)
			keys := oauthTestKeyRing(t)
			id := oauthTestInstallation(t, pool, keys, -1)
			worker, api := NewTokenProvider(pool, keys, nil), NewTokenProvider(pool, keys, nil)
			ctx := t.Context()
			lease := uuid.New()
			exec := func(sql string, args ...any) {
				t.Helper()
				if _, err := pool.Exec(ctx, sql, args...); err != nil {
					t.Fatal(err)
				}
			}
			exec("UPDATE integrations SET code='rkrs_compact_fields' WHERE id=(SELECT integration_id FROM installations WHERE id=$1)", id)
			exec("UPDATE oauth_credentials SET lease_token=$2,lease_until=now()-interval '1 hour' WHERE installation_id=$1", id, lease)
			expiry := time.Now().Add(30 * time.Minute).UTC().Truncate(time.Second)
			if mode == "expired" {
				expiry = expiry.Add(-time.Hour)
			}
			api.rememberPending(id, pendingRotation{expiresAt: expiry, observedVersion: 1, leaseToken: lease, token: Token{AccessToken: "late", RefreshToken: "next", ExpiresIn: 3600}})
			prev, err := worker.observeAbandoned(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = worker.observeAbandoned(ctx, prev); err != nil {
				t.Fatal(err)
			}
			assertOAuthInstallationStatus(t, pool, id, "reauth_required")
			if mode == "disabled" {
				exec("UPDATE installations SET status='disabled',updated_at=now() WHERE id=$1", id)
			}
			if mode == "replaced" {
				exec("UPDATE oauth_credentials SET lease_token=gen_random_uuid() WHERE installation_id=$1", id)
			}
			api.retryPending(ctx, slog.New(slog.DiscardHandler))
			if mode == "replaced" {
				assertOAuthInstallationStatus(t, pool, id, "reauth_required")
				assertStoredRefresh(t, pool, keys, id, "refresh-initial", 1)
				return
			}
			if mode == "disabled" {
				assertOAuthInstallationStatus(t, pool, id, "disabled")
				return
			}
			assertOAuthInstallationStatus(t, pool, id, "active")
			assertStoredRefresh(t, pool, keys, id, "next", 2)
			var saved time.Time
			if err = pool.QueryRow(ctx, "SELECT expires_at FROM oauth_credentials WHERE installation_id=$1", id).Scan(&saved); err != nil || !saved.Equal(expiry) {
				t.Fatalf("expiry %v %v", saved, err)
			}
		})
	}
}
