package oauth

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"net/url"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sk1fy/amocrm-pro/internal/testkit"
)

func TestScopedReauthorizationRejectsWrongAccountAndStaleLinks(t *testing.T) {
	pool := testkitPostgresForServiceCallback(t)
	ctx := t.Context()
	keys := oauthTestKeyRing(t)
	store := NewStore(pool, keys)
	integration := oauthTestIntegration(t, store)
	const domain = "fixture-reauthorization.amocrm.ru"
	const accountID int64 = 1610
	first, err := store.SaveInstallation(ctx, integration, Account{ID: accountID}, domain,
		Token{AccessToken: "existing-access", RefreshToken: "existing-refresh", ExpiresIn: 3600})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO platform_lifecycle_integrations(integration_id,product_code) VALUES($1,'fixture-reauth')`, integration.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO platform_lifecycle_scope(integration_id,account_id) VALUES($1,$2)`, integration.ID, accountID); err != nil {
		t.Fatal(err)
	}
	setStatus := func(status string) {
		t.Helper()
		if _, err := pool.Exec(ctx, `UPDATE installations SET status=$2 WHERE id=$1`, first.ID, status); err != nil {
			t.Fatal(err)
		}
	}
	setStatus("reauth_required")
	returnedID := accountID + 1
	disableDuringLookup := false
	var reviseDuringLookup uuid.UUID
	exchanges := 0
	gateway := &serviceCallbackGateway{
		exchangeCode: func(context.Context, string, string, string, string, string) (Token, error) {
			exchanges++
			return Token{AccessToken: "new-access", RefreshToken: "new-refresh", ExpiresIn: 3600}, nil
		},
		getAccount: func(context.Context, string, string) (Account, error) {
			if disableDuringLookup {
				setStatus("disabled")
			}
			if reviseDuringLookup != uuid.Nil {
				if _, err := pool.Exec(ctx, `UPDATE installations SET status='reauth_required' WHERE id=$1`, reviseDuringLookup); err != nil {
					t.Fatal(err)
				}
			}
			return Account{ID: returnedID}, nil
		},
	}
	service, err := NewService(store, keys, gateway, time.Minute, 5*time.Second,
		InstallLimits{Rate: 2, Burst: 8, InactiveTTL: time.Minute, MaxEntries: 100})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.StartReauthorization(ctx, first.ID, 0); err != nil {
		t.Fatalf("scoped installation awaiting lifecycle history could not start reauthorization: %v", err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO platform_lifecycle_cursors(installation_id,generation,sequence,authorization_sequence,closed)
		VALUES($1,1,2,2,false)`, first.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := service.StartReauthorization(ctx, first.ID, 0); !errors.Is(err, ErrInvalidState) {
		t.Fatalf("stale cursorless link worked after lifecycle cursor appeared: %v", err)
	}
	start := func() string {
		t.Helper()
		destination, err := service.StartReauthorization(ctx, first.ID, 2)
		if err != nil {
			t.Fatal(err)
		}
		redirect, err := url.Parse(destination)
		if err != nil || redirect.Query().Get("client_id") != integration.ClientID || redirect.Query().Get("state") == "" {
			t.Fatalf("invalid reauthorization redirect: %v", err)
		}
		return redirect.Query().Get("state")
	}
	if _, err := service.StartReauthorization(ctx, first.ID, 1); !errors.Is(err, ErrInvalidState) {
		t.Fatalf("stale link accepted: %v", err)
	}
	if _, err := service.Callback(ctx, start(), "fixture-code", "fixture-other.amocrm.ru"); !errors.Is(err, ErrInvalidState) || exchanges != 0 {
		t.Fatalf("wrong origin used OAuth: %v (exchanges %d)", err, exchanges)
	}
	state := start()
	const legacyOAuthStateLimit = 256
	if len(scopedStateHashInput(state)) <= legacyOAuthStateLimit || len(state) > legacyOAuthStateLimit {
		t.Fatal("scoped digest input must exceed the legacy limit while the public state fits")
	}
	oldDigest := sha256.Sum256([]byte(state))
	var matchesOldCore bool
	if err := pool.QueryRow(ctx, `SELECT EXISTS(SELECT FROM oauth_states WHERE state_hash=$1)`,
		oldDigest[:]).Scan(&matchesOldCore); err != nil || matchesOldCore {
		t.Fatalf("old Core can consume scoped state: %v", err)
	}
	if _, err := service.Callback(ctx, state, "fixture-code", domain); !errors.Is(err, ErrInvalidState) || exchanges != 1 {
		t.Fatalf("wrong returned account accepted: %v (exchanges %d)", err, exchanges)
	}
	var installations, version int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM installations WHERE integration_id=$1`, integration.ID).Scan(&installations); err != nil || installations != 1 {
		t.Fatalf("unexpected installations = %d: %v", installations, err)
	}

	if _, err := service.Callback(ctx, state, "fixture-code", domain); !errors.Is(err, ErrInvalidState) || exchanges != 1 {
		t.Fatalf("wrong account state could be replayed: %v", err)
	}
	returnedID = accountID
	disableDuringLookup = true
	if _, err := service.Callback(ctx, start(), "fixture-disabled-code", domain); !errors.Is(err, ErrInvalidState) {
		t.Fatalf("installation disabled during exchange was changed: %v", err)
	}
	if err := pool.QueryRow(ctx, `SELECT token_version FROM oauth_credentials WHERE installation_id=$1`, first.ID).Scan(&version); err != nil || version != 1 {
		t.Fatalf("rejected OAuth changed token version to %d: %v", version, err)
	}
	if _, err := service.StartReauthorization(ctx, first.ID, 2); !errors.Is(err, ErrInvalidState) {
		t.Fatalf("disabled installation link accepted: %v", err)
	}
	setStatus("reauth_required")
	disableDuringLookup = false
	result, err := service.Callback(ctx, start(), "fixture-new-code", domain)
	if err != nil || result.ID != first.ID || result.AccountID != accountID || result.Status != "active" ||
		result.browserReturnURL != "https://"+domain+"/amo-market/#"+integration.Code {
		t.Fatalf("reauthorization = %+v, %v", result, err)
	}
	if _, err := service.StartReauthorization(ctx, first.ID, 2); !errors.Is(err, ErrInvalidState) {
		t.Fatalf("link worked after authorization: %v", err)
	}
	const legacyDomain = "fixture-legacy.amocrm.ru"
	legacyAccount := Account{ID: accountID + 2}
	legacy, err := store.SaveInstallation(ctx, integration, legacyAccount, legacyDomain,
		Token{AccessToken: "old-legacy-access", RefreshToken: "old-legacy-refresh", ExpiresIn: 3600})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE installations SET status='reauth_required' WHERE id=$1`, legacy.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := service.StartReauthorization(ctx, legacy.ID, 0); !errors.Is(err, ErrInvalidState) {
		t.Fatalf("unbound installation link accepted: %v", err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO platform_observation_bindings(installation_id,integration_id,amo_account_id,product_code)
		VALUES($1,$2,$3,'fixture-reauth')`, legacy.ID, integration.ID, legacyAccount.ID); err != nil {
		t.Fatal(err)
	}
	startLegacy := func() string {
		t.Helper()
		destination, err := service.StartReauthorization(ctx, legacy.ID, 0)
		if err != nil {
			t.Fatal(err)
		}
		redirect, err := url.Parse(destination)
		if err != nil || redirect.Query().Get("state") == "" {
			t.Fatalf("invalid legacy reauthorization redirect: %v", err)
		}
		return redirect.Query().Get("state")
	}
	returnedID = legacyAccount.ID
	reviseDuringLookup = legacy.ID
	if _, err := service.Callback(ctx, startLegacy(), "fixture-legacy-code", legacyDomain); !errors.Is(err, ErrInvalidState) {
		t.Fatalf("changed legacy installation was overwritten: %v", err)
	}
	reviseDuringLookup = uuid.Nil
	if result, err := service.Callback(ctx, startLegacy(), "fixture-new-legacy-code", legacyDomain); err != nil || result.ID != legacy.ID {
		t.Fatalf("legacy reauthorization = %+v, %v", result, err)
	}

}

func TestServiceCallbackConsumesStateOnceConcurrently(t *testing.T) {
	pool := testkitPostgresForServiceCallback(t)
	keys := oauthTestKeyRing(t)
	store := NewStore(pool, keys)
	integration := oauthTestIntegration(t, store)
	state, _, err := store.CreateState(context.Background(), integration.ID, "/widget", time.Minute)
	if err != nil {
		t.Fatal(err)
	}

	var exchangeCalls atomic.Int32
	gateway := &serviceCallbackGateway{
		exchangeCode: func(context.Context, string, string, string, string, string) (Token, error) {
			exchangeCalls.Add(1)
			return Token{
				AccessToken:  "callback-access",
				RefreshToken: "callback-refresh",
				ExpiresIn:    3600,
			}, nil
		},
		getAccount: func(context.Context, string, string) (Account, error) {
			return Account{ID: 501, Subdomain: "callback-race"}, nil
		},
	}
	service, serviceErr := NewService(store, keys, gateway, time.Minute, 5*time.Second, InstallLimits{Rate: 2, Burst: 8, InactiveTTL: 10 * time.Minute, MaxEntries: 10_000})
	if serviceErr != nil {
		t.Fatal(serviceErr)
	}

	start := make(chan struct{})
	results := make(chan InstallationResult, 2)
	errorsByCaller := make(chan error, 2)
	var callers sync.WaitGroup
	callers.Add(2)
	for range 2 {
		go func() {
			defer callers.Done()
			<-start
			result, callbackErr := service.Callback(
				context.Background(),
				state,
				"single-use-code",
				"https://callback-race.amocrm.ru",
			)
			results <- result
			errorsByCaller <- callbackErr
		}()
	}
	close(start)
	callers.Wait()
	close(results)
	close(errorsByCaller)

	successes := 0
	replays := 0
	for callbackErr := range errorsByCaller {
		switch {
		case callbackErr == nil:
			successes++
		case errors.Is(callbackErr, ErrInvalidState):
			replays++
		default:
			t.Fatalf("unexpected callback error: %v", callbackErr)
		}
	}
	if successes != 1 || replays != 1 {
		t.Fatalf("callback results: successes=%d replays=%d", successes, replays)
	}
	if calls := exchangeCalls.Load(); calls != 1 {
		t.Fatalf("code exchange calls = %d, want 1", calls)
	}

	nonEmptyResults := 0
	for result := range results {
		if result.ID != uuid.Nil {
			nonEmptyResults++
			if result.AccountID != 501 || result.Status != "active" || result.browserReturnURL != "" {
				t.Fatalf("unexpected successful callback result: %#v", result)
			}
		}
	}
	if nonEmptyResults != 1 {
		t.Fatalf("non-empty callback results = %d, want 1", nonEmptyResults)
	}
}

func TestServiceCallbackAtomicallyPersistsAuthorization(t *testing.T) {
	pool := testkitPostgresForServiceCallback(t)
	keys := oauthTestKeyRing(t)
	store := NewStore(pool, keys)
	integration, err := store.EnsureIntegration(context.Background(), IntegrationInput{
		Code:          "rkrs_compact_fields",
		ClientID:      uuid.NewString(),
		ClientSecret:  "synthetic-client-secret",
		RedirectURI:   "https://service.example.test/oauth/amocrm/callback",
		WebhookEvents: []string{"update_lead", "add_contact"},
	})
	if err != nil {
		t.Fatal(err)
	}
	state, _, err := store.CreateState(context.Background(), integration.ID, "/widget/authorized", time.Minute)
	if err != nil {
		t.Fatal(err)
	}

	var exchangeAccountDomain, exchangeClientID, exchangeClientSecret string
	var exchangeRedirectURI, exchangeCode, accountLookupToken string
	gateway := &serviceCallbackGateway{
		exchangeCode: func(
			_ context.Context,
			accountDomain, clientID, clientSecret, redirectURI, code string,
		) (Token, error) {
			exchangeAccountDomain = accountDomain
			exchangeClientID = clientID
			exchangeClientSecret = clientSecret
			exchangeRedirectURI = redirectURI
			exchangeCode = code
			return Token{
				AccessToken:  "service-access-token",
				RefreshToken: "service-refresh-token",
				ExpiresIn:    7200,
			}, nil
		},
		getAccount: func(_ context.Context, accountDomain, accessToken string) (Account, error) {
			if accountDomain != "callback-success.amocrm.ru" {
				t.Fatalf("account lookup domain = %q", accountDomain)
			}
			accountLookupToken = accessToken
			return Account{ID: 90210, Subdomain: "callback-success"}, nil
		},
	}
	service, serviceErr := NewService(store, keys, gateway, time.Minute, 5*time.Second, InstallLimits{Rate: 2, Burst: 8, InactiveTTL: 10 * time.Minute, MaxEntries: 10_000})
	if serviceErr != nil {
		t.Fatal(serviceErr)
	}

	result, err := service.Callback(
		context.Background(),
		state,
		"authorization-code",
		"https://callback-success.amocrm.ru/",
	)
	if err != nil {
		t.Fatal(err)
	}
	if result.ID == uuid.Nil || result.AccountID != 90210 || result.Status != "active" {
		t.Fatalf("unexpected installation result: %#v", result)
	}
	if result.browserReturnURL != "https://callback-success.amocrm.ru/amo-market/#rkrs_compact_fields" {
		t.Fatalf("browser return URL = %q", result.browserReturnURL)
	}
	if exchangeAccountDomain != "callback-success.amocrm.ru" ||
		exchangeClientID != integration.ClientID ||
		exchangeClientSecret != "synthetic-client-secret" ||
		exchangeRedirectURI != integration.RedirectURI ||
		exchangeCode != "authorization-code" ||
		accountLookupToken != "service-access-token" {
		t.Fatalf(
			"unexpected gateway arguments: domain=%q client_id=%q secret=%q redirect=%q code=%q account_token=%q",
			exchangeAccountDomain,
			exchangeClientID,
			exchangeClientSecret,
			exchangeRedirectURI,
			exchangeCode,
			accountLookupToken,
		)
	}

	var accountID int64
	var accountDomain, installationStatus, webhookStatus string
	var webhookSettings []byte
	if err := pool.QueryRow(context.Background(), `
		SELECT account_id, account_domain, status, webhook_status, webhook_settings
		FROM installations WHERE id=$1`, result.ID,
	).Scan(&accountID, &accountDomain, &installationStatus, &webhookStatus, &webhookSettings); err != nil {
		t.Fatal(err)
	}
	var events []string
	if err := json.Unmarshal(webhookSettings, &events); err != nil {
		t.Fatal(err)
	}
	if accountID != 90210 || accountDomain != "callback-success.amocrm.ru" ||
		installationStatus != "active" || webhookStatus != "pending" ||
		len(events) != 2 || events[0] != "update_lead" || events[1] != "add_contact" {
		t.Fatalf(
			"unexpected installation: account_id=%d domain=%q status=%q webhook_status=%q events=%v",
			accountID,
			accountDomain,
			installationStatus,
			webhookStatus,
			events,
		)
	}

	var accessCiphertext, refreshCiphertext []byte
	var keyVersion int
	var tokenVersion int64
	if err := pool.QueryRow(context.Background(), `
		SELECT access_token_ciphertext, refresh_token_ciphertext, key_version, token_version
		FROM oauth_credentials WHERE installation_id=$1`, result.ID,
	).Scan(&accessCiphertext, &refreshCiphertext, &keyVersion, &tokenVersion); err != nil {
		t.Fatal(err)
	}
	accessToken, err := keys.Open(keyVersion, accessCiphertext, credentialsAAD(result.ID))
	if err != nil {
		t.Fatal(err)
	}
	refreshToken, err := keys.Open(keyVersion, refreshCiphertext, credentialsAAD(result.ID))
	if err != nil {
		t.Fatal(err)
	}
	if string(accessToken) != "service-access-token" ||
		string(refreshToken) != "service-refresh-token" || tokenVersion != 1 {
		t.Fatalf(
			"unexpected credentials: access=%q refresh=%q version=%d",
			accessToken,
			refreshToken,
			tokenVersion,
		)
	}

	var reconcileJobs, auditRecords, stateConsumptions, codeClaims int
	if err := pool.QueryRow(context.Background(), `
		SELECT
			(SELECT count(*) FROM jobs
			 WHERE installation_id=$1 AND type='webhook.reconcile'
			   AND payload->>'installation_id'=$1::text),
			(SELECT count(*) FROM audit_log
			 WHERE installation_id=$1 AND actor_type='oauth'
			   AND action='installation.authorized' AND object_id=$1::text),
			(SELECT count(*) FROM oauth_states
			 WHERE integration_id=$2 AND consumed_at IS NOT NULL AND metadata->>'kind' IS DISTINCT FROM 'widget_install'),
			(SELECT count(*) FROM oauth_states
			 WHERE integration_id=$2 AND consumed_at IS NOT NULL AND metadata->>'kind'='widget_install')`,
		result.ID, integration.ID,
	).Scan(&reconcileJobs, &auditRecords, &stateConsumptions, &codeClaims); err != nil {
		t.Fatal(err)
	}
	if reconcileJobs != 1 || auditRecords != 1 || stateConsumptions != 1 || codeClaims != 1 {
		t.Fatalf(
			"authorization side effects: reconcile_jobs=%d audit=%d consumed_states=%d code_claims=%d",
			reconcileJobs,
			auditRecords,
			stateConsumptions, codeClaims,
		)
	}
}

type serviceCallbackGateway struct {
	exchangeCode func(context.Context, string, string, string, string, string) (Token, error)
	getAccount   func(context.Context, string, string) (Account, error)
}

func testkitPostgresForServiceCallback(t *testing.T) *pgxpool.Pool {
	t.Helper()
	pool := testkit.Postgres(t)
	testkit.Reset(t, pool)
	return pool
}

func (g *serviceCallbackGateway) ExchangeCode(
	ctx context.Context,
	accountDomain, clientID, clientSecret, redirectURI, code string,
) (Token, error) {
	return g.exchangeCode(ctx, accountDomain, clientID, clientSecret, redirectURI, code)
}

func (*serviceCallbackGateway) Refresh(
	context.Context,
	string,
	string,
	string,
	string,
	string,
) (Token, error) {
	return Token{}, errors.New("unexpected token refresh")
}

func (g *serviceCallbackGateway) GetAccount(
	ctx context.Context,
	accountDomain, accessToken string,
) (Account, error) {
	return g.getAccount(ctx, accountDomain, accessToken)
}
