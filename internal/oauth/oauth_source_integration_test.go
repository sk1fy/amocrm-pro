package oauth

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	wire "github.com/sk1fy/amocrm-pro/internal/platformlifecycle"
)

func TestOAuthSourcesStoredInCoreAuditAndPlatformEvent(t *testing.T) {
	pool := testkitPostgresForServiceCallback(t)
	ctx := context.Background()
	keys := oauthTestKeyRing(t)
	store := NewStore(pool, keys)
	store.SetInstallPolicy(func(context.Context, uuid.UUID) (bool, error) { return true, nil })
	const product = "rkrs_compact_fields"
	integration, err := store.EnsureIntegration(ctx, IntegrationInput{
		Code: product, ClientID: uuid.NewString(), ClientSecret: "synthetic-source-secret",
		RedirectURI:   "https://service.example.test/oauth/amocrm/callback",
		WebhookEvents: []string{"add_lead"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO platform_lifecycle_integrations(integration_id,product_code,auto_enroll)
		VALUES($1,$2,true)`, integration.ID, product); err != nil {
		t.Fatal(err)
	}
	currentAccount := int64(0)
	var exchanges int
	gateway := &serviceCallbackGateway{
		exchangeCode: func(_ context.Context, _, _, _, _, code string) (Token, error) {
			exchanges++
			return Token{AccessToken: "source-access-" + code, RefreshToken: "source-refresh-" + code, ExpiresIn: 3600}, nil
		},
		getAccount: func(context.Context, string, string) (Account, error) {
			return Account{ID: currentAccount, Subdomain: "source"}, nil
		},
	}
	service, err := NewService(store, keys, gateway, time.Minute, 5*time.Second,
		InstallLimits{Rate: 2, Burst: 8, InactiveTTL: time.Minute, MaxEntries: 100})
	if err != nil {
		t.Fatal(err)
	}
	run := func(name, source string, account int64, call func() (InstallationResult, error)) {
		t.Helper()
		currentAccount = account
		result, err := call()
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if result.ID == uuid.Nil || result.AccountID != account {
			t.Fatalf("%s result = %+v", name, result)
		}
		var auditSource, auditAccount, auditEvent string
		var auditMetadata string
		if err := pool.QueryRow(ctx, `
			SELECT metadata->>'oauth_source', metadata->>'account_id', metadata->>'event_id', metadata::text
			FROM audit_log WHERE installation_id=$1 AND action='installation.authorized'
			ORDER BY id DESC LIMIT 1`, result.ID).Scan(&auditSource, &auditAccount, &auditEvent, &auditMetadata); err != nil {
			t.Fatal(err)
		}
		if auditSource != source || auditAccount != jsonNumber(account) || auditEvent == "" {
			t.Fatalf("%s audit = %s/%s/%s", name, auditSource, auditAccount, auditEvent)
		}
		if strings.Contains(auditMetadata, "source-access") || strings.Contains(auditMetadata, "synthetic-source-secret") {
			t.Fatalf("%s audit leaked credentials: %s", name, auditMetadata)
		}
		var event testAuditEvent
		var body []byte
		if err := pool.QueryRow(ctx, `SELECT event_id,body FROM platform_lifecycle_ledger
			WHERE installation_id=$1 AND event_id=$2`, result.ID, auditEvent).Scan(&event.ID, &body); err != nil {
			t.Fatal(err)
		}
		decoded, err := wire.DecodeEvent(body)
		if err != nil || decoded.OAuthSource != source || decoded.Account != jsonNumber(account) ||
			decoded.AccountDomain != "source.amocrm.ru" || decoded.ID != event.ID {
			t.Fatalf("%s lifecycle event = %+v, %v", name, decoded, err)
		}
		var jobs int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM jobs
			WHERE installation_id=$1 AND type='platform.lifecycle_delivery' AND resource_id=$2`,
			result.ID, auditEvent).Scan(&jobs); err != nil || jobs != 1 {
			t.Fatalf("%s delivery jobs = %d, err = %v", name, jobs, err)
		}
	}

	state, _, err := store.CreateState(ctx, integration.ID, "", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	run("state", wire.OAuthSourceState, 7101, func() (InstallationResult, error) {
		return service.Callback(ctx, state, "state-code", "source.amocrm.ru")
	})
	run("from_widget", wire.OAuthSourceFromWidget, 7102, func() (InstallationResult, error) {
		return service.InstallCallback(ctx, integration.ClientID, "widget-code", "source.amocrm.ru")
	})
	var privateResult InstallationResult
	run("private", wire.OAuthSourcePrivate, 7103, func() (InstallationResult, error) {
		var err error
		privateResult, err = service.installCallback(ctx, integration.ClientID, "private-code", "source.amocrm.ru", true)
		return privateResult, err
	})
	if privateResult.browserReturnURL != "https://source.amocrm.ru/amo-market/#"+product {
		t.Fatalf("private return = %q", privateResult.browserReturnURL)
	}

	secondState, _, err := store.CreateState(ctx, integration.ID, "", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = service.Callback(ctx, secondState, "state-code", "source.amocrm.ru"); !errors.Is(err, ErrInvalidState) {
		t.Fatalf("code replay under second state: %v", err)
	}
	beforeAudits, beforeLedger := 0, 0
	if err := pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM audit_log WHERE action='installation.authorized'),
		(SELECT count(*) FROM platform_lifecycle_ledger)`).Scan(&beforeAudits, &beforeLedger); err != nil {
		t.Fatal(err)
	}
	if _, err := service.installCallback(ctx, integration.ClientID, "private-code", "source.amocrm.ru", true); !errors.Is(err, ErrInvalidState) {
		t.Fatalf("private replay = %v", err)
	}
	if exchanges != 3 {
		t.Fatalf("code exchanges = %d, want 3", exchanges)
	}
	var afterAudits, afterLedger int
	if err := pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM audit_log WHERE action='installation.authorized'),
		(SELECT count(*) FROM platform_lifecycle_ledger)`).Scan(&afterAudits, &afterLedger); err != nil {
		t.Fatal(err)
	}
	if afterAudits != beforeAudits || afterLedger != beforeLedger {
		t.Fatal("replayed one-use code changed audit or lifecycle ledger")
	}
}

type testAuditEvent struct {
	ID uuid.UUID
}

func jsonNumber(value int64) string {
	raw, _ := json.Marshal(value)
	return string(raw)
}
