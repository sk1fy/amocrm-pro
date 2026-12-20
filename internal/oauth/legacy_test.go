package oauth

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sk1fy/amocrm-pro/internal/integration/amocrm"
	wire "github.com/sk1fy/amocrm-pro/internal/platformlifecycle"
	"github.com/sk1fy/amocrm-pro/internal/testkit"
)

func TestLegacyInventoryCannotReplaceInstallation(t *testing.T) {
	pool := testkit.Postgres(t)
	testkit.Reset(t, pool)
	keys := oauthTestKeyRing(t)
	id := oauthTestInstallation(t, pool, keys, -1)
	if _, err := pool.Exec(t.Context(), "UPDATE integrations SET code='rkrs_compact_fields' WHERE id=(SELECT integration_id FROM installations WHERE id=$1)", id); err != nil {
		t.Fatal(err)
	}
	s := NewStore(pool, keys)
	for _, tc := range []struct {
		domain string
		apply  bool
		want   string
	}{{"tenant.amocrm.ru", true, "existing"}, {"other.amocrm.ru", false, "missing"}, {"other.amocrm.ru", true, "needs_oauth"}, {"evil.test", true, "invalid"}} {
		got, err := s.RecoverLegacy(t.Context(), nil, LegacyGrant{Code: "rkrs_compact_fields", Domain: tc.domain}, tc.apply)
		if got != tc.want || err != nil {
			t.Fatalf("%v: %s %v", tc, got, err)
		}
	}
}

type legacyStub struct{ active bool }

func (legacyStub) GetAccount(context.Context, string, string) (Account, error) {
	return Account{ID: 81, Subdomain: "verified"}, nil
}

func (s legacyStub) CheckWidget(context.Context, string, string, string) (amocrm.WidgetCheck, error) {
	if s.active {
		return amocrm.WidgetCheck{State: amocrm.WidgetStateActive}, nil
	}
	return amocrm.WidgetCheck{State: amocrm.WidgetStateUnknown}, nil
}

func TestLegacyImportRequiresVerifiedAccountAndCatalog(t *testing.T) {
	ctx := t.Context()
	pool := testkit.Postgres(t)
	testkit.Reset(t, pool)
	s := NewStore(pool, oauthTestKeyRing(t))
	i, err := s.EnsureIntegration(ctx, IntegrationInput{Code: "rkrs_compact_fields", ClientID: uuid.NewString(), ClientSecret: "synthetic-client-secret", RedirectURI: "https://service.example.test/oauth/amocrm/callback", WebhookEvents: []string{}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = pool.Exec(ctx, "INSERT INTO platform_lifecycle_integrations(integration_id,product_code,auto_enroll) VALUES($1,$2,true)", i.ID, i.Code); err != nil {
		t.Fatal(err)
	}
	g := LegacyGrant{Code: i.Code, ClientID: i.ClientID, AccountID: 81, Domain: "verified.amocrm.ru", Access: "test-access", Refresh: "test-refresh", Expires: time.Now().Add(time.Hour)}
	s.SetLegacyCheck(func(context.Context, wire.LegacyCheck) (bool, error) { return false, nil })
	s.SetInstallPolicy(func(context.Context, uuid.UUID) (bool, error) { return true, nil })
	if got, _ := s.RecoverLegacy(ctx, legacyStub{true}, g, true); got != "platform_conflict" {
		t.Fatal(got)
	}
	s.SetLegacyCheck(func(context.Context, wire.LegacyCheck) (bool, error) { return true, nil })
	allowed := false
	s.SetInstallPolicy(func(context.Context, uuid.UUID) (bool, error) { return allowed, nil })
	if got, _ := s.RecoverLegacy(ctx, legacyStub{}, g, true); got != "widget_unverified" {
		t.Fatal(got)
	}
	if got, err := s.RecoverLegacy(ctx, legacyStub{true}, g, true); got != "save_failed" || !errors.Is(err, ErrProductArchived) {
		t.Fatalf("policy %s %v", got, err)
	}
	allowed = true
	for _, expected := range []string{"staged", "pending"} {
		if got, err := s.RecoverLegacy(ctx, legacyStub{true}, g, true); got != expected || err != nil {
			t.Fatalf("recovery %s %v", got, err)
		}
	}
	other := g
	other.AccountID++
	if got, err := s.RecoverLegacy(ctx, nil, other, false); got != "identity_conflict" || !errors.Is(err, errLegacyConflict) {
		t.Fatal(got, err)
	}
	other = g
	other.Domain = "another.amocrm.ru"
	if got, err := s.RecoverLegacy(ctx, nil, other, true); got != "identity_conflict" || !errors.Is(err, errLegacyConflict) {
		t.Fatal(got, err)
	}
	var n int
	err = pool.QueryRow(ctx, `SELECT count(*) FROM installations a JOIN platform_lifecycle_ledger l ON a.id=l.installation_id JOIN audit_log g ON g.installation_id=a.id AND g.action='oauth.legacy_staged' AND a.status='pending' WHERE a.account_id=81 AND l.sequence=1`).Scan(&n)
	if err != nil || n != 1 {
		t.Fatalf("journal and audit %d %v", n, err)
	}
}
