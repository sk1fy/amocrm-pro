package oauth

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sk1fy/amocrm-pro/internal/corelifecycle"
	"github.com/sk1fy/amocrm-pro/internal/integration/amocrm"
	"github.com/sk1fy/amocrm-pro/internal/jobs"
	wire "github.com/sk1fy/amocrm-pro/internal/platformlifecycle"
	"github.com/sk1fy/amocrm-pro/internal/testkit"
)

type disconnectTestGateway struct {
	account      int64
	probe        func(token string) error
	refresh      func() (Token, error)
	refreshCalls atomic.Int32
	check        func(token, client string) (amocrm.WidgetCheck, error)
	checkedToken string
}

func (g *disconnectTestGateway) ExchangeCode(context.Context, string, string, string, string, string) (Token, error) {
	return Token{}, context.Canceled
}
func (g *disconnectTestGateway) Refresh(context.Context, string, string, string, string, string) (Token, error) {
	g.refreshCalls.Add(1)
	if g.refresh != nil {
		return g.refresh()
	}
	return Token{}, &amocrm.APIError{Kind: amocrm.ErrorUnauthorized, StatusCode: 401,
		Category: amocrm.OAuthCategoryAmbiguousUnauthorized}
}
func (g *disconnectTestGateway) GetAccount(_ context.Context, _, token string) (Account, error) {
	if g.probe != nil {
		if err := g.probe(token); err != nil {
			return Account{}, err
		}
	}
	return Account{ID: g.account}, nil
}
func (g *disconnectTestGateway) CheckWidget(_ context.Context, _, token, client string) (amocrm.WidgetCheck, error) {
	g.checkedToken = token
	if g.check != nil {
		return g.check(token, client)
	}
	return amocrm.WidgetCheck{State: amocrm.WidgetStateActive, Version: "1.0.0", Reason: "active_true"}, nil
}

func TestDisconnectVerificationUsesAllowedAccountSourceAndRejectsOAuthAlone(t *testing.T) {
	const secret = "synthetic-disconnect-secret"
	setup := func(t *testing.T, account int64, withFallback bool) (*pgxpool.Pool, *Store, Integration, uuid.UUID) {
		t.Helper()
		pool := testkit.Postgres(t)
		testkit.Reset(t, pool)
		ctx := context.Background()
		keys := oauthTestKeyRing(t)
		store := NewStore(pool, keys)
		store.SetInstallPolicy(func(context.Context, uuid.UUID) (bool, error) { return true, nil })
		integration, err := store.EnsureIntegration(ctx, IntegrationInput{
			Code: "rkrs_compact_fields", ClientID: uuid.NewString(), ClientSecret: secret,
			RedirectURI: "https://core.test/oauth/amocrm/callback", WebhookEvents: []string{},
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `INSERT INTO platform_lifecycle_integrations(integration_id,product_code,auto_enroll)
			VALUES($1,'rkrs_compact_fields',true)`, integration.ID); err != nil {
			t.Fatal(err)
		}
		token := Token{AccessToken: "expired-access", RefreshToken: "expired-refresh", ExpiresIn: -10}
		result, err := store.SaveInstallation(ctx, integration, Account{ID: account}, "verify.amocrm.ru", token)
		if err != nil {
			t.Fatal(err)
		}
		if withFallback {
			fallback, err := store.EnsureIntegration(ctx, IntegrationInput{
				Code: "rkrs_client_avatar", ClientID: uuid.NewString(), ClientSecret: "fallback-secret",
				RedirectURI: "https://core.test/oauth/amocrm/callback", WebhookEvents: []string{},
			})
			if err != nil {
				t.Fatal(err)
			}
			if _, err = pool.Exec(ctx, `INSERT INTO platform_lifecycle_integrations(integration_id,product_code,auto_enroll) VALUES($1,'rkrs_client_avatar',true)`, fallback.ID); err != nil {
				t.Fatal(err)
			}
			if _, err := store.SaveInstallation(ctx, fallback, Account{ID: account}, "verify.amocrm.ru",
				Token{AccessToken: "candidate-access", RefreshToken: "candidate-refresh", ExpiresIn: 3600}); err != nil {
				t.Fatal(err)
			}
		}
		return pool, store, integration, result.ID
	}
	enqueue := func(t *testing.T, store *Store, integration Integration, account int64, hookReason string) (jobs.Job, string) {
		t.Helper()
		accountText := strconv.FormatInt(account, 10)
		mac := hmac.New(sha256.New, []byte(secret))
		mac.Write([]byte(integration.ClientID + "|" + accountText))
		signature := hex.EncodeToString(mac.Sum(nil))
		target := "/oauth/amocrm/disconnect?client_uuid=" + integration.ClientID + "&account_id=" + accountText + "&signature=" + signature
		if hookReason != "" {
			target += "&hook_reason=" + hookReason
		}
		w := httptest.NewRecorder()
		NewDisconnectHandler(store).ServeHTTP(w, httptest.NewRequest(http.MethodGet, target, nil))
		if w.Code != http.StatusAccepted {
			t.Fatalf("hook status = %d", w.Code)
		}
		var jobID uuid.UUID
		if err := store.pool.QueryRow(context.Background(), `SELECT id FROM jobs
			WHERE type=$1 ORDER BY created_at DESC,id DESC LIMIT 1`, DisconnectJobType).Scan(&jobID); err != nil {
			t.Fatal(err)
		}
		var installation uuid.UUID
		if err := store.pool.QueryRow(context.Background(), `SELECT installation_id FROM jobs WHERE id=$1`, jobID).Scan(&installation); err != nil {
			t.Fatal(err)
		}
		job, err := jobs.NewStore(store.pool).GetForInstallation(context.Background(), jobID, installation)
		if err != nil {
			t.Fatal(err)
		}
		return job, signature
	}
	runJob := func(t *testing.T, pool *pgxpool.Pool, handler jobs.Handler, job jobs.Job) json.RawMessage {
		t.Helper()
		ctx := context.Background()
		_, err := pool.Exec(ctx, `UPDATE jobs SET status='processing',attempts=1,locked_by='fixture',
			locked_until=now()+interval '1 minute' WHERE id=$1`, job.ID)
		if err != nil {
			t.Fatal(err)
		}
		job.Attempts = 1
		result, err := handler(ctx, job)
		if err != nil {
			t.Fatalf("disconnect job: %v", err)
		}
		if err := jobs.NewStore(pool).CompleteWithObserver(ctx, job, "fixture", result, 0, DisconnectCompletion); err != nil {
			t.Fatal(err)
		}
		return result
	}

	for _, tc := range []struct {
		name                                               string
		reason                                             string
		fallback, stand, flag, replay, reauthorize, expect bool
		rotation                                           string
	}{
		{name: "fresh independent inactive row", reason: "active_false", fallback: true, expect: true},
		{name: "verified same check rotation", reason: "active_false", fallback: true, expect: true, rotation: "current"},
		{name: "rotation from another request", reason: "active_false", fallback: true, rotation: "other"},
		{name: "production absent row", reason: "widget_row_absent", fallback: true},
		{name: "stand without flag", stand: true},
		{name: "stand live", stand: true, flag: true, expect: true},
		{name: "stand absent row", stand: true, flag: true, fallback: true, reason: "widget_row_absent", expect: true},
		{name: "stand incomplete list", stand: true, flag: true, fallback: true, reason: "active_field_missing"},
		{name: "stand wrong pair", flag: true},
		{name: "stand replay", stand: true, replay: true, expect: true},
		{name: "stand replay after new authorization", stand: true, replay: true, reauthorize: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const account = int64(8199)
			const flag = "CORE_TEST_SINGLE_INSTALLATION_DISCONNECT_CONFIRM"
			const origin = "https://test-admin.rkrs.ru"
			t.Setenv("PUBLIC_BASE_URL", origin)
			t.Setenv(flag, "true")
			_, err := corelifecycle.TestDisconnectEnabled()
			if err != nil && (tc.flag || tc.replay) {
				t.Skip("test stand build only")
			}
			t.Setenv(flag, strconv.FormatBool(tc.flag))
			ctx := context.Background()
			pool, store, integration, id := setup(t, account, tc.fallback)
			if tc.stand {
				if _, err = pool.Exec(ctx, `UPDATE integrations SET redirect_uri=$1 WHERE id=$2`, origin+"/oauth/amocrm/callback", integration.ID); err != nil {
					t.Fatal(err)
				}
				if _, err = pool.Exec(ctx, `UPDATE installations SET account_domain='amotehrkrs.amocrm.ru' WHERE id=$1`, id); err != nil {
					t.Fatal(err)
				}
			}
			job, _ := enqueue(t, store, integration, account, wire.HookReasonIntegrationUninstalled)
			gateway := &disconnectTestGateway{account: account, check: func(string, string) (amocrm.WidgetCheck, error) {
				state := amocrm.WidgetStateUnknown
				if tc.reason == "active_false" {
					state = amocrm.WidgetStateInactive
				}
				return amocrm.WidgetCheck{State: state, Reason: tc.reason}, nil
			}}
			if tc.rotation != "" {
				gateway.refresh = func() (Token, error) {
					return Token{AccessToken: "fresh-access", RefreshToken: "fresh-refresh", ExpiresIn: 3600}, nil
				}
				if tc.rotation == "other" {
					if _, err = NewTokenProvider(pool, store.cipher, gateway).Token(ctx, id); err != nil {
						t.Fatal(err)
					}
				}
			}
			result := runJob(t, pool, NewDisconnectJobHandler(store, gateway), job)
			var outcome disconnectOutcome
			if err = json.Unmarshal(result, &outcome); err != nil {
				t.Fatal(err)
			}
			if (outcome.Outcome == DisconnectOutcomeConfirmed) != (tc.expect && !tc.replay) {
				t.Fatalf("unexpected outcome %s", result)
			}
			lifecycle := corelifecycle.NewStore(pool)
			if tc.replay {
				if tc.reauthorize {
					if _, err = store.SaveInstallation(ctx, integration, Account{ID: account}, "amotehrkrs.amocrm.ru", Token{AccessToken: "fresh", RefreshToken: "new", ExpiresIn: 3600}); err != nil {
						t.Fatal(err)
					}
				}
				if yes, err := lifecycle.RetryTestDisconnect(ctx, id, job.ID, true); err != nil || yes {
					t.Fatalf("flag off confirmed=%t error=%v", yes, err)
				}
				t.Setenv(flag, "true")
				for _, apply := range []bool{false, true} {
					if yes, err := lifecycle.RetryTestDisconnect(ctx, id, job.ID, apply); err != nil || yes != tc.expect {
						t.Fatalf("apply=%t confirmed=%t error=%v", apply, yes, err)
					}
				}
				if yes, err := lifecycle.RetryTestDisconnect(ctx, id, job.ID, true); err != nil || yes {
					t.Fatalf("repeated apply=%t error=%v", yes, err)
				}
			}
			recorded, err := lifecycle.DisconnectRecorded(ctx, id, job.ID)
			if err != nil || recorded != tc.expect {
				t.Fatalf("recorded=%v, error=%v", recorded, err)
			}
		})
	}

	t.Run("explicit false does not close on last admin revocation", func(t *testing.T) {
		const account = int64(8101)
		pool, store, integration, installation := setup(t, account, true)
		job, _ := enqueue(t, store, integration, account, wire.HookReasonLastAdminUserAccessRevoked)
		gateway := &disconnectTestGateway{account: account, refresh: func() (Token, error) {
			return Token{}, &amocrm.APIError{Kind: amocrm.ErrorValidation, StatusCode: 400,
				Category: amocrm.OAuthCategoryInvalidGrant, InvalidRefreshToken: true}
		}, check: func(token, client string) (amocrm.WidgetCheck, error) {
			if client != integration.ClientID {
				t.Fatalf("checked client = %q, want %q", client, integration.ClientID)
			}
			if token != "candidate-access" {
				t.Fatalf("used %q instead of allowed same-account credential", token)
			}
			return amocrm.WidgetCheck{State: amocrm.WidgetStateInactive, Reason: "active_false"}, nil
		}}
		received := time.Now().UTC().Add(-time.Minute).Truncate(time.Microsecond)
		if _, err := pool.Exec(context.Background(), `UPDATE jobs SET created_at=$2 WHERE id=$1`, job.ID, received); err != nil {
			t.Fatal(err)
		}
		job.CreatedAt = received
		result := runJob(t, pool, NewDisconnectJobHandler(store, gateway), job)
		var outcome disconnectOutcome
		if json.Unmarshal(result, &outcome) != nil || outcome.Outcome != DisconnectOutcomeReview {
			t.Fatalf("outcome = %s", result)
		}
		if gateway.refreshCalls.Load() != 1 || gateway.checkedToken != "candidate-access" {
			t.Fatalf("refresh calls=%d checked=%q", gateway.refreshCalls.Load(), gateway.checkedToken)
		}
		var status string
		if err := pool.QueryRow(context.Background(), `SELECT status FROM installations WHERE id=$1`, installation).Scan(&status); err != nil || status == "uninstalled" {
			t.Fatalf("installation status = %q, %v", status, err)
		}
		var count int
		if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM platform_lifecycle_diagnostic_ledger WHERE installation_id=$1 AND check_id=$2`, installation, job.ID).Scan(&count); err != nil || count != 2 {
			t.Fatalf("missing diagnostics: %d, %v", count, err)
		}
		var hookReason string
		if err := pool.QueryRow(context.Background(), `SELECT metadata->>'hook_reason' FROM audit_log
			WHERE installation_id=$1 AND action='disconnect.received' ORDER BY id DESC LIMIT 1`, installation).Scan(&hookReason); err != nil || hookReason != wire.HookReasonLastAdminUserAccessRevoked {
			t.Fatalf("received hook reason = %q, %v", hookReason, err)
		}
	})

	t.Run("two ambiguous refresh 401 failures separated by successful install do not retry eight times", func(t *testing.T) {
		const account = int64(8105)
		pool, store, integration, installation := setup(t, account, false)
		job, _ := enqueue(t, store, integration, account, wire.HookReasonLastAdminUserAccessRevoked)
		gateway := &disconnectTestGateway{account: account, refresh: func() (Token, error) {
			return Token{}, &amocrm.APIError{Kind: amocrm.ErrorUnauthorized, StatusCode: 401,
				Category: amocrm.OAuthCategoryAmbiguousUnauthorized}
		}}
		handler := NewDisconnectJobHandler(store, gateway)
		result := runJob(t, pool, handler, job)
		var outcome disconnectOutcome
		if json.Unmarshal(result, &outcome) != nil || outcome.Outcome != DisconnectOutcomeReview {
			t.Fatalf("first failure outcome = %s", result)
		}
		if gateway.refreshCalls.Load() != 1 {
			t.Fatalf("first refresh calls = %d, want 1", gateway.refreshCalls.Load())
		}
		var status string
		if err := pool.QueryRow(context.Background(), `SELECT status FROM installations WHERE id=$1`, installation).Scan(&status); err != nil || status != "reauth_required" {
			t.Fatalf("first failure status = %q, %v", status, err)
		}
		// A successful OAuth install between the two failures reopens the installation.
		reauthorized, err := store.SaveInstallation(context.Background(), integration, Account{ID: account}, "verify.amocrm.ru",
			Token{AccessToken: "fresh-access", RefreshToken: "fresh-refresh", ExpiresIn: 3600})
		if err != nil || reauthorized.ID != installation {
			t.Fatalf("successful install = %+v, %v", reauthorized, err)
		}
		if err := pool.QueryRow(context.Background(), `SELECT status FROM installations WHERE id=$1`, installation).Scan(&status); err != nil || status != "active" {
			t.Fatalf("installed status = %q, %v", status, err)
		}
		// The old queued hook is superseded by the new authorization and does not touch credentials.
		if _, err := handler(context.Background(), job); err != nil {
			t.Fatalf("old hook after reinstall: %v", err)
		}
		if gateway.refreshCalls.Load() != 1 {
			t.Fatalf("old hook repeated refresh: %d", gateway.refreshCalls.Load())
		}
		if err := pool.QueryRow(context.Background(), `SELECT status FROM installations WHERE id=$1`, installation).Scan(&status); err != nil || status != "active" {
			t.Fatalf("old hook changed installed status = %q, %v", status, err)
		}
		// Expire the newly installed token and deliver a new signed signal: another single 401, not eight attempts.
		if _, err := pool.Exec(context.Background(), `UPDATE oauth_credentials SET expires_at=now()-interval '1 minute' WHERE installation_id=$1`, installation); err != nil {
			t.Fatal(err)
		}
		second, _ := enqueue(t, store, integration, account, wire.HookReasonLastAdminUserAccessRevoked)
		result = runJob(t, pool, NewDisconnectJobHandler(store, gateway), second)
		if json.Unmarshal(result, &outcome) != nil || outcome.Outcome != DisconnectOutcomeReview {
			t.Fatalf("second failure outcome = %s", result)
		}
		if gateway.refreshCalls.Load() != 2 {
			t.Fatalf("total refresh calls = %d, want 2 (no eight repeats)", gateway.refreshCalls.Load())
		}
		var uninstalled, confirmedEvents int
		if err := pool.QueryRow(context.Background(), `SELECT
			(SELECT count(*) FROM installations WHERE id=$1 AND status='uninstalled'),
			(SELECT count(*) FROM platform_lifecycle_ledger WHERE installation_id=$1 AND convert_from(body,'UTF8')::jsonb->>'kind'='uninstalled')`,
			installation).Scan(&uninstalled, &confirmedEvents); err != nil || uninstalled != 0 || confirmedEvents != 0 {
			t.Fatalf("ambiguous 401 falsely closed installation: %d/%d, %v", uninstalled, confirmedEvents, err)
		}
	})

	t.Run("active widget keeps installation despite revoked oauth", func(t *testing.T) {
		const account = int64(8102)
		pool, store, integration, installation := setup(t, account, true)
		job, _ := enqueue(t, store, integration, account, wire.HookReasonIntegrationUninstalled)
		gateway := &disconnectTestGateway{account: account, refresh: func() (Token, error) {
			return Token{}, &amocrm.APIError{Kind: amocrm.ErrorValidation, StatusCode: 400,
				Category: amocrm.OAuthCategoryInvalidGrant, InvalidRefreshToken: true}
		}, check: func(token, _ string) (amocrm.WidgetCheck, error) {
			if token != "candidate-access" {
				t.Fatalf("unexpected token %q", token)
			}
			return amocrm.WidgetCheck{State: amocrm.WidgetStateActive, Version: "2.0.1", Reason: "active_true"}, nil
		}}
		var signals int
		if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM platform_lifecycle_diagnostic_ledger
			WHERE installation_id=$1 AND kind='disconnect_received' AND check_id=$2`, installation, job.ID).Scan(&signals); err != nil || signals != 1 {
			t.Fatalf("immediate disconnect signal diagnostic = %d, %v", signals, err)
		}
		result := runJob(t, pool, NewDisconnectJobHandler(store, gateway), job)
		var outcome disconnectOutcome
		if json.Unmarshal(result, &outcome) != nil || outcome.Outcome != DisconnectOutcomeOAuthRevoked {
			t.Fatalf("outcome = %s", result)
		}
		var results int
		if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM platform_lifecycle_diagnostic_ledger
			WHERE installation_id=$1 AND kind='disconnect_oauth_revoked' AND check_id=$2`, installation, job.ID).Scan(&results); err != nil || results != 1 {
			t.Fatalf("disconnect result diagnostic = %d, %v", results, err)
		}
		var status string
		if err := pool.QueryRow(context.Background(), `SELECT status FROM installations WHERE id=$1`, installation).Scan(&status); err != nil || status != "reauth_required" {
			t.Fatalf("installation status = %q, %v", status, err)
		}
		var closed int
		if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM platform_lifecycle_ledger
			WHERE installation_id=$1 AND convert_from(body,'UTF8')::jsonb->>'kind'='uninstalled'`, installation).Scan(&closed); err != nil || closed != 0 {
			t.Fatalf("unexpected uninstall ledger rows = %d, %v", closed, err)
		}
		var action string
		if err := pool.QueryRow(context.Background(), `SELECT action FROM audit_log
			WHERE installation_id=$1 AND action LIKE 'disconnect.%' ORDER BY id DESC LIMIT 1`, installation).Scan(&action); err != nil || action != "disconnect.oauth_revoked" {
			t.Fatalf("outcome audit = %q, %v", action, err)
		}
		if gateway.refreshCalls.Load() != 1 {
			t.Fatalf("refresh calls = %d", gateway.refreshCalls.Load())
		}
	})

	t.Run("no verification source ends in review without repeated refresh", func(t *testing.T) {
		const account = int64(8103)
		pool, store, integration, installation := setup(t, account, false)
		job, _ := enqueue(t, store, integration, account, "unexpected_unsigned_value")
		gateway := &disconnectTestGateway{account: account, refresh: func() (Token, error) {
			return Token{}, &amocrm.APIError{Kind: amocrm.ErrorUnauthorized, StatusCode: 401,
				Category: amocrm.OAuthCategoryAmbiguousUnauthorized}
		}}
		result := runJob(t, pool, NewDisconnectJobHandler(store, gateway), job)
		var outcome disconnectOutcome
		if json.Unmarshal(result, &outcome) != nil || outcome.Outcome != DisconnectOutcomeReview ||
			outcome.Reason != "no_verification_source_ambiguous_unauthorized" {
			t.Fatalf("outcome = %s", result)
		}
		if gateway.refreshCalls.Load() != 1 {
			t.Fatalf("refresh calls = %d, want one", gateway.refreshCalls.Load())
		}
		var status string
		if err := pool.QueryRow(context.Background(), `SELECT status FROM installations WHERE id=$1`, installation).Scan(&status); err != nil || status != "reauth_required" {
			t.Fatalf("rejected refresh left status %q, %v", status, err)
		}
		var reason string
		if err := pool.QueryRow(context.Background(), `SELECT metadata->>'reason' FROM audit_log
			WHERE installation_id=$1 AND action='disconnect.review' ORDER BY id DESC LIMIT 1`, installation).Scan(&reason); err != nil || reason != "no_verification_source_ambiguous_unauthorized" {
			t.Fatalf("review reason = %q, %v", reason, err)
		}
		var hookReason string
		if err := pool.QueryRow(context.Background(), `SELECT metadata->>'hook_reason' FROM audit_log
			WHERE installation_id=$1 AND action='disconnect.received' ORDER BY id DESC LIMIT 1`, installation).Scan(&hookReason); err != nil || hookReason != wire.HookReasonUnknown {
			t.Fatalf("unknown hook reason = %q, %v", hookReason, err)
		}
		var uninstalled int
		if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM installations WHERE id=$1 AND status='uninstalled'`, installation).Scan(&uninstalled); err != nil || uninstalled != 0 {
			t.Fatalf("review closed installation: %d %v", uninstalled, err)
		}
	})

	t.Run("absent widget row is not proof of removal", func(t *testing.T) {
		const account = int64(8104)
		pool, store, integration, installation := setup(t, account, true)
		job, _ := enqueue(t, store, integration, account, "")
		gateway := &disconnectTestGateway{account: account, refresh: func() (Token, error) {
			return Token{}, &amocrm.APIError{Kind: amocrm.ErrorValidation, StatusCode: 400,
				Category: amocrm.OAuthCategoryInvalidGrant, InvalidRefreshToken: true}
		}, check: func(string, string) (amocrm.WidgetCheck, error) {
			return amocrm.WidgetCheck{State: amocrm.WidgetStateUnknown, Reason: "widget_row_absent"}, nil
		}}
		result := runJob(t, pool, NewDisconnectJobHandler(store, gateway), job)
		var outcome disconnectOutcome
		if json.Unmarshal(result, &outcome) != nil || outcome.Outcome != DisconnectOutcomeReview || outcome.Reason != "widget_row_absent" {
			t.Fatalf("outcome = %s", result)
		}
		var status string
		if err := pool.QueryRow(context.Background(), `SELECT status FROM installations WHERE id=$1`, installation).Scan(&status); err != nil || status == "uninstalled" {
			t.Fatalf("absence closed installation: %q %v", status, err)
		}
		var hookReason string
		if err := pool.QueryRow(context.Background(), `SELECT metadata->>'hook_reason' FROM audit_log
			WHERE installation_id=$1 AND action='disconnect.received' ORDER BY id DESC LIMIT 1`, installation).Scan(&hookReason); err != nil || hookReason != wire.HookReasonMissing {
			t.Fatalf("missing hook reason = %q, %v", hookReason, err)
		}
		var unsafe string
		if err := pool.QueryRow(context.Background(), `SELECT string_agg(metadata::text, ' ') FROM audit_log WHERE installation_id=$1`, installation).Scan(&unsafe); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(unsafe, secret) || strings.Contains(unsafe, "candidate-access") || strings.Contains(unsafe, "signature") {
			t.Fatalf("audit leaked sensitive data")
		}
	})
}
