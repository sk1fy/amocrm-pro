package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/sk1fy/amocrm-pro/internal/corelifecycle"
	"github.com/sk1fy/amocrm-pro/internal/integration/amocrm"
	"github.com/sk1fy/amocrm-pro/internal/oauth"
	"github.com/sk1fy/amocrm-pro/internal/platform/cryptox"
	wire "github.com/sk1fy/amocrm-pro/internal/platformlifecycle"
	"github.com/sk1fy/amocrm-pro/internal/testkit"
	"github.com/sk1fy/amocrm-pro/internal/widgetauth"
	"github.com/sk1fy/amocrm-pro/internal/widgetcors"
	"github.com/sk1fy/amocrm-pro/internal/widgetlimit"
	"github.com/sk1fy/amocrm-pro/internal/widgetusage"
)

func TestActivationContactNameSource(t *testing.T) {
	for _, product := range []string{"rkrs_client_avatar", "rkrs_dynamic_fields", "rkrs_advanced_fields", "rkrs_compact_fields"} {
		if !requiresActivationName(product) {
			t.Errorf("%s must collect the contact name from its form", product)
		}
	}
	if requiresActivationName("rkrs_system_check") {
		t.Error("system check must keep using the amoCRM profile name")
	}
}

type activationTestApplier struct {
	blocked   bool
	activated bool
	calls     int
	contact   *wire.ActivationContact
	delay     chan struct{}
	failAfter bool
}

func (a *activationTestApplier) Apply(ctx context.Context, input wire.ActivationRequest) (wire.ActivationResult, error) {
	a.calls++
	if a.blocked {
		return wire.ActivationResult{}, corelifecycle.ErrWidgetBlocked
	}
	if a.delay != nil {
		select {
		case <-a.delay:
		case <-ctx.Done():
			return wire.ActivationResult{}, ctx.Err()
		}
	}
	if input.Contact != nil {
		if a.contact != nil && *a.contact != *input.Contact {
			return wire.ActivationResult{}, corelifecycle.ErrActivationUnavailable
		}
		a.contact = input.Contact
		a.activated = true
		if a.failAfter {
			a.failAfter = false
			return wire.ActivationResult{}, errors.New("lost Platform response")
		}
	}
	return wire.ActivationResult{Activated: a.activated}, nil
}

type activationTestProfiles struct {
	name string
	err  error
}

func (p *activationTestProfiles) WidgetActivationProfile(context.Context, uuid.UUID, int64, bool) (amocrm.ActivationProfile, error) {
	if p.err != nil {
		return amocrm.ActivationProfile{}, p.err
	}
	return amocrm.ActivationProfile{Name: p.name, Email: "employee@example.invalid", Role: "Администратор"}, nil
}

func TestWidgetActivationEpisodeRetryAndLostResponse(t *testing.T) {
	ctx := t.Context()
	pool := testkit.Postgres(t)
	testkit.Reset(t, pool)
	keys, err := cryptox.NewKeyRing(map[int][]byte{1: bytes.Repeat([]byte{6}, 32)}, 1)
	checkAccessTest(t, err)
	oauthStore := oauth.NewStore(pool, keys)
	pilot := newAccessPilot(t, ctx, oauthStore, "rkrs_compact_fields", proofTestAccount)
	manifest, err := json.Marshal(wire.Manifest{Version: 1, Integrations: []wire.Mapping{{
		Integration: pilot.integration.ID, ProductCode: pilot.product, Accounts: []string{pilot.selector()},
	}}})
	checkAccessTest(t, err)
	journal := corelifecycle.NewStore(pool)
	checkAccessTest(t, journal.Bootstrap(ctx, manifest))
	pilot.save(t, ctx, oauthStore)

	auth, err := widgetauth.NewAuthenticator(widgetauth.NewStore(pool), keys)
	checkAccessTest(t, err)
	limiter, err := widgetlimit.New(widgetlimit.Config{
		IntegrationRate: 100, IntegrationBurst: 100, InstallationRate: 100, InstallationBurst: 100,
		InactiveTTL: time.Minute, MaxEntries: 16,
	}, nil)
	checkAccessTest(t, err)
	cors := widgetcors.Middleware(widgetcors.NewPostgresAuthorizer(pool))
	router := chi.NewRouter()
	applier := &activationTestApplier{}
	profiles := &activationTestProfiles{name: "Сотрудник"}
	registerWidgetActivation(router, journal, profiles, applier, func(consume bool, next http.Handler) http.Handler {
		return protectWidgetRoute(auth, limiter, cors, consume, next)
	}, cors)
	registerWidgetUsage(router, widgetusage.NewStore(pool), journal.AccessProofScope, applier, func(consume bool, next http.Handler) http.Handler {
		return protectWidgetRoute(auth, limiter, cors, consume, next)
	}, cors)
	requestPath := func(path, method, body, jti string, want int) (*httptest.ResponseRecorder, map[string]any) {
		t.Helper()
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.Header.Set("Origin", proofTestOrigin)
		r.Header.Set("Content-Type", "application/json")
		for key, value := range pilot.sdk(t, jti) {
			r.Header.Set(key, value)
		}
		response := httptest.NewRecorder()
		router.ServeHTTP(response, r)
		if response.Code != want {
			t.Fatalf("%s status = %d, want %d: %s", method, response.Code, want, response.Body)
		}
		var decoded map[string]any
		if response.Body.Len() > 0 && response.Code != http.StatusUnauthorized {
			checkAccessTest(t, json.Unmarshal(response.Body.Bytes(), &decoded))
		}
		return response, decoded
	}
	request := func(method, body string, want int) (*httptest.ResponseRecorder, map[string]any) {
		t.Helper()
		return requestPath(widgetActivationPath, method, body, uuid.NewString(), want)
	}
	// Preflight is served without a disposable token.
	preflight := httptest.NewRequest(http.MethodOptions, widgetActivationPath, nil)
	preflight.Header.Set("Origin", proofTestOrigin)
	preflight.Header.Set("Access-Control-Request-Method", "POST")
	preflight.Header.Set("Access-Control-Request-Headers", "X-Auth-Token, Content-Type")
	preflightResponse := httptest.NewRecorder()
	router.ServeHTTP(preflightResponse, preflight)
	if preflightResponse.Code != http.StatusNoContent || preflightResponse.Header().Get("Access-Control-Allow-Origin") != proofTestOrigin {
		t.Fatalf("preflight = %d %v", preflightResponse.Code, preflightResponse.Header())
	}

	_, preview := request(http.MethodGet, "", http.StatusOK)
	episode, _ := preview["episode"].(string)
	if episode == "" || preview["activated"] != false || preview["profile"] == nil {
		t.Fatalf("unactivated GET = %v", preview)
	}
	// A stale episode from another authorization is rejected before Platform.
	request(http.MethodPost, `{"episode":"stale","name":"Тест","phone":"+79001234567","consent_version":"contact-v1"}`, http.StatusConflict)
	if applier.calls != 1 {
		t.Fatalf("stale POST reached Platform: %d calls", applier.calls)
	}
	// A lost response after Platform stored the contact is retryable, and GET confirms it.
	applier.failAfter = true
	response, _ := request(http.MethodPost, `{"episode":"`+episode+`","name":"Тест","phone":"+79001234567","consent_version":"contact-v1"}`, http.StatusServiceUnavailable)
	if response.Header().Get("Retry-After") != "2" || !strings.Contains(response.Body.String(), `"retryable":true`) {
		t.Fatalf("temporary error = %v %s", response.Header(), response.Body)
	}
	_, confirmed := request(http.MethodGet, "", http.StatusOK)
	if confirmed["activated"] != true || confirmed["episode"] != episode {
		t.Fatalf("GET after lost response = %v", confirmed)
	}
	var confirmations int
	checkAccessTest(t, pool.QueryRow(ctx, `SELECT count(*) FROM widget_activation_confirmations WHERE installation_id=$1 AND generation=1`, pilot.installation).Scan(&confirmations))
	if confirmations != 1 {
		t.Fatalf("activation confirmation rows = %d", confirmations)
	}
	// The public usage route consumes a distinct disposable token on each
	// attempt. The same intent with a fresh token remains idempotent.
	input := widgetUsageRequest{Episode: episode, Feature: wire.FeatureCompactApplied, EventID: uuid.New(), AppliedAt: time.Now().UTC()}
	usage := func(token string, status int) {
		t.Helper()
		raw, err := json.Marshal(input)
		checkAccessTest(t, err)
		_, got := requestPath(widgetUsagePath, http.MethodPost, string(raw), token, status)
		if status == http.StatusAccepted && got["event_id"] != input.EventID.String() {
			t.Fatalf("receipt: %v", got)
		}
	}
	jti := uuid.NewString()
	usage(jti, http.StatusAccepted)
	usage(jti, http.StatusUnauthorized)
	usage(uuid.NewString(), http.StatusAccepted)
	applier.blocked = true
	usage(uuid.NewString(), http.StatusForbidden)
	applier.blocked = false
	input.Feature = wire.FeatureAvatarApplied
	usage(uuid.NewString(), http.StatusForbidden)
	input.Feature = wire.FeatureCompactApplied
	// Concurrent different input cannot silently replace the first contact.
	request(http.MethodPost, `{"episode":"`+episode+`","name":"Другой","phone":"+79000000000","consent_version":"contact-v1"}`, http.StatusConflict)
	if applier.contact.Name != "Тест" {
		t.Fatal("contact changed")
	}
	// A new OAuth revision invalidates a stale form without clearing the activation.
	_, err = oauthStore.SaveInstallation(ctx, pilot.integration, oauth.Account{ID: pilot.account}, "proof.amocrm.ru",
		oauth.Token{AccessToken: "test-access-2", RefreshToken: "test-refresh-2", ExpiresIn: 3600})
	checkAccessTest(t, err)
	_, current := request(http.MethodGet, "", http.StatusOK)
	if current["activated"] != true || current["episode"] == episode || current["episode"] == "" {
		t.Fatalf("reauthorized GET episode = %v (old %s)", current, episode)
	}
	request(http.MethodPost, `{"episode":"`+episode+`","name":"Старый","phone":"+79001234567","consent_version":"contact-v1"}`, http.StatusConflict)

	request(http.MethodPost, `{"name":"Старый","phone":"+79001234567","consent_version":"contact-v1"}`, http.StatusConflict)
	usage(uuid.NewString(), http.StatusConflict)
	// Simulate an unactivated installation with a temporary profile outage.
	applier.activated = false
	applier.contact = nil
	// Platform delay is surfaced as a retryable temporary failure without a second contact.
	profiles.err = errors.New("temporary profile outage")
	response, _ = request(http.MethodGet, "", http.StatusServiceUnavailable)
	if response.Header().Get("Retry-After") != "2" {
		t.Fatalf("profile outage = %d %v", response.Code, response.Header())
	}
	profiles.err = nil
	legacy := `{"name":"Тест","phone":"+79001234567","consent_version":"contact-v1"}`
	request(http.MethodPost, legacy, http.StatusConflict)
	request(http.MethodGet, "", http.StatusOK)
	_, err = pool.Exec(ctx, `UPDATE widget_activation_reads SET observed_at=now()-interval '11 minutes' WHERE installation_id=$1`, pilot.installation)
	checkAccessTest(t, err)
	request(http.MethodPost, legacy, http.StatusConflict)
	request(http.MethodGet, "", http.StatusOK)
	request(http.MethodPost, legacy, http.StatusOK)
	// A GET from the previous authorization cannot authorize a new POST.
	_, err = oauthStore.SaveInstallation(ctx, pilot.integration, oauth.Account{ID: pilot.account}, "proof.amocrm.ru",
		oauth.Token{AccessToken: "test-access-3", RefreshToken: "test-refresh-3", ExpiresIn: 3600})
	checkAccessTest(t, err)
	request(http.MethodPost, legacy, http.StatusConflict)
}

func TestConnectionAdmissionAndRecovery(t *testing.T) {
	ctx := t.Context()
	pool := testkit.Postgres(t)
	testkit.Reset(t, pool)
	keys, err := cryptox.NewKeyRing(map[int][]byte{1: bytes.Repeat([]byte{6}, 32)}, 1)
	checkAccessTest(t, err)
	oauthStore := oauth.NewStore(pool, keys)
	pilot := newAccessPilot(t, ctx, oauthStore, "rkrs_compact_fields", proofTestAccount)
	manifest, err := json.Marshal(wire.Manifest{Version: 1, Integrations: []wire.Mapping{{
		Integration: pilot.integration.ID, ProductCode: pilot.product, Accounts: []string{pilot.selector()},
	}}})
	checkAccessTest(t, err)
	journal := corelifecycle.NewStore(pool)
	checkAccessTest(t, journal.Bootstrap(ctx, manifest))
	pilot.save(t, ctx, oauthStore)

	auth, err := widgetauth.NewAuthenticator(widgetauth.NewStatusStore(pool), keys)
	checkAccessTest(t, err)
	limiter, err := widgetlimit.New(widgetlimit.Config{
		IntegrationRate: 100, IntegrationBurst: 100, InstallationRate: 100, InstallationBurst: 100,
		InactiveTTL: time.Minute, MaxEntries: 16,
	}, nil)
	checkAccessTest(t, err)

	router := chi.NewRouter()
	registerWidgetConnection(router, journal, auth, limiter)
	call := func(jti string, want int, revoked bool) {
		t.Helper()
		req := httptest.NewRequest("GET", "/api/v1/widget/connection", nil)
		for k, v := range pilot.sdk(t, jti) {
			req.Header.Set(k, v)
		}
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		if w.Code != want || strings.Contains(w.Body.String(), "oauth_revoked") != revoked {
			t.Fatalf("got %d %s", w.Code, w.Body)
		}
	}
	jti := uuid.NewString()
	call(jti, 204, false)
	call(jti, 401, false)
	for _, state := range []string{"pending", "authorizing"} {
		_, err = pool.Exec(ctx, "UPDATE installations SET status=$2 WHERE id=$1", pilot.installation, state)
		checkAccessTest(t, err)
		call(uuid.NewString(), 401, false)
	}
	_, err = pool.Exec(ctx, "UPDATE installations SET status='reauth_required',updated_at=now() WHERE id=$1", pilot.installation)
	checkAccessTest(t, err)
	call(uuid.NewString(), 401, false)
	_, err = pool.Exec(ctx, `INSERT INTO platform_lifecycle_diagnostic_ledger(event_id,installation_id,check_id,kind,body) VALUES(gen_random_uuid(),$1,gen_random_uuid(),'disconnect_oauth_revoked','{}')`, pilot.installation)
	checkAccessTest(t, err)
	jti = uuid.NewString()
	call(jti, 401, true)
	call(jti, 401, false)
	low, err := widgetlimit.New(widgetlimit.Config{IntegrationRate: 1, IntegrationBurst: 1, InstallationRate: 0.01, InstallationBurst: 1, InactiveTTL: time.Hour, MaxEntries: 8}, nil)
	checkAccessTest(t, err)
	original := router
	router = chi.NewRouter()
	registerWidgetConnection(router, journal, auth, low)
	call(uuid.NewString(), 401, true)
	rejected := uuid.NewString()
	call(rejected, 429, false)
	var spent bool
	checkAccessTest(t, pool.QueryRow(ctx, "SELECT EXISTS(SELECT FROM used_widget_tokens WHERE jti=$1)", rejected).Scan(&spent))
	if spent {
		t.Fatal("limited revoked request consumed JTI")
	}
	router = original
	pilot.save(t, ctx, oauthStore)
	call(uuid.NewString(), 204, false)
}
