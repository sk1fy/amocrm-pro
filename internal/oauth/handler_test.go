package oauth

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sk1fy/amocrm-pro/internal/oauthlimit"
)

type fakeFlow struct {
	scopedInstall func(bool) (InstallationResult, error)
	start         func(context.Context, string, string) (string, error)
	callback      func(context.Context, string, string, string) (InstallationResult, error)
	install       func(context.Context, string, string, string) (InstallationResult, error)
}

func (f fakeFlow) Start(ctx context.Context, code, returnURL string) (string, error) {
	return f.start(ctx, code, returnURL)
}

func (f fakeFlow) Callback(ctx context.Context, state, code, referer string) (InstallationResult, error) {
	return f.callback(ctx, state, code, referer)
}

func (f fakeFlow) installCallback(ctx context.Context, clientID, code, referer string, private bool) (InstallationResult, error) {
	if f.scopedInstall != nil {
		return f.scopedInstall(private)
	}
	return f.install(ctx, clientID, code, referer)
}

func testHandler(flow fakeFlow, consume func(context.Context, string)) *Handler {
	if consume == nil {
		consume = func(context.Context, string) {}
	}
	return &Handler{flow: flow, consume: consume, logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
}

func requestIDRecorder() *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	w.Header().Set("X-Request-ID", "11111111-1111-1111-1111-111111111111")
	return w
}

func decodeOAuthError(t *testing.T, body []byte) (code, message, requestID string, retryable bool) {
	t.Helper()
	var payload struct {
		Error struct {
			Code      string `json:"code"`
			Message   string `json:"message"`
			RequestID string `json:"request_id"`
			Retryable bool   `json:"retryable"`
		} `json:"error"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		t.Fatalf("decode error envelope: %v body=%s", err, body)
	}
	return payload.Error.Code, payload.Error.Message, payload.Error.RequestID, payload.Error.Retryable
}

func TestStartKeepsUnknownIntegrationIndistinguishable(t *testing.T) {
	var seen []string
	h := testHandler(fakeFlow{start: func(_ context.Context, code, _ string) (string, error) {
		seen = append(seen, code)
		if code == "known" {
			return "", errors.New("database unavailable")
		}
		return "", ErrIntegrationNotFound
	}}, nil)
	bodies := map[string]string{}
	for _, code := range []string{"known", "unknown"} {
		req := httptest.NewRequest(http.MethodGet, "/oauth/amocrm/start?integration_code="+code, nil)
		w := requestIDRecorder()
		h.Start(w, req)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("%s status=%d body=%s", code, w.Code, w.Body.String())
		}
		bodies[code] = w.Body.String()
		gotCode, message, requestID, retryable := decodeOAuthError(t, w.Body.Bytes())
		if gotCode != "invalid_argument" || message != "cannot start authorization" || retryable ||
			requestID != "11111111-1111-1111-1111-111111111111" || strings.Contains(w.Body.String(), code) {
			t.Fatalf("%s envelope=%s", code, w.Body.String())
		}
	}
	if bodies["known"] != bodies["unknown"] {
		t.Fatalf("start error bodies differ: %q vs %q", bodies["known"], bodies["unknown"])
	}
	if len(seen) != 2 {
		t.Fatal("start was not invoked")
	}
}

func TestStartRedirectsWhenAuthorizationBegins(t *testing.T) {
	h := testHandler(fakeFlow{start: func(context.Context, string, string) (string, error) {
		return "https://www.amocrm.ru/oauth?client_id=x&state=y&mode=popup", nil
	}}, nil)
	req := httptest.NewRequest(http.MethodGet, "/oauth/amocrm/start?integration_code=known", nil)
	w := requestIDRecorder()
	h.Start(w, req)
	if w.Code != http.StatusFound || w.Header().Get("Location") != "https://www.amocrm.ru/oauth?client_id=x&state=y&mode=popup" {
		t.Fatalf("redirect: status=%d location=%s", w.Code, w.Header().Get("Location"))
	}
}

func TestStartRejectsOversizedQueryWithoutCallingFlow(t *testing.T) {
	called := false
	h := testHandler(fakeFlow{start: func(context.Context, string, string) (string, error) {
		called = true
		return "", nil
	}}, nil)
	req := httptest.NewRequest(http.MethodGet, "/oauth/amocrm/start?integration_code="+strings.Repeat("a", maxIntegrationCode+1), nil)
	w := requestIDRecorder()
	h.Start(w, req)
	if called || w.Code != http.StatusBadRequest {
		t.Fatalf("oversized start: called=%t status=%d", called, w.Code)
	}
	code, message, _, retryable := decodeOAuthError(t, w.Body.Bytes())
	if code != "invalid_argument" || message != "cannot start authorization" || retryable {
		t.Fatalf("oversized envelope=%s", w.Body.String())
	}
}

func TestCallbackCreatesInstallationAndMapsErrors(t *testing.T) {
	result := InstallationResult{ID: uuid.MustParse("22222222-2222-2222-2222-222222222222"), AccountID: 7, Status: "active"}
	h := testHandler(fakeFlow{callback: func(_ context.Context, state, code, referer string) (InstallationResult, error) {
		if state != "state-1" || code != "auth-code" || referer != "https://example.amocrm.ru" {
			t.Fatalf("callback args %q %q %q", state, code, referer)
		}
		return result, nil
	}}, nil)
	req := httptest.NewRequest(http.MethodGet, "/oauth/amocrm/callback?state=state-1&code=auth-code&referer=https://example.amocrm.ru", nil)
	w := requestIDRecorder()
	h.Callback(w, req)
	if w.Code != http.StatusCreated {
		t.Fatalf("created: %d %s", w.Code, w.Body.String())
	}
	var got InstallationResult
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || got != result {
		t.Fatalf("result=%+v err=%v", got, err)
	}

	h = testHandler(fakeFlow{callback: func(context.Context, string, string, string) (InstallationResult, error) {
		return InstallationResult{}, ErrInvalidState
	}}, nil)
	w = requestIDRecorder()
	h.Callback(w, httptest.NewRequest(http.MethodGet, "/oauth/amocrm/callback?state=used&code=x&referer=https://example.amocrm.ru", nil))
	if w.Code != http.StatusBadRequest {
		t.Fatalf("invalid state status=%d", w.Code)
	}
	code, message, _, retryable := decodeOAuthError(t, w.Body.Bytes())
	if code != "invalid_argument" || message != "authorization failed; restart authorization" || retryable {
		t.Fatalf("invalid state envelope=%s", w.Body.String())
	}

	h = testHandler(fakeFlow{callback: func(context.Context, string, string, string) (InstallationResult, error) {
		return InstallationResult{}, errors.New("token endpoint 502")
	}}, nil)
	w = requestIDRecorder()
	h.Callback(w, httptest.NewRequest(http.MethodGet, "/oauth/amocrm/callback?state=ok&code=x&referer=https://example.amocrm.ru", nil))
	if w.Code != http.StatusBadGateway {
		t.Fatalf("upstream status=%d", w.Code)
	}
	code, message, _, retryable = decodeOAuthError(t, w.Body.Bytes())
	if code != "unavailable" || message != "authorization failed; restart authorization" || retryable || strings.Contains(w.Body.String(), "token endpoint") {
		t.Fatalf("upstream envelope=%s", w.Body.String())
	}
}

func TestCallbackReturnsCompactFieldsBrowserToWidget(t *testing.T) {
	const widgetURL = "https://tenant.amocrm.ru/amo-market/#rkrs_compact_fields"
	result := InstallationResult{ID: uuid.New(), AccountID: 7, Status: "active", browserReturnURL: widgetURL}
	for _, test := range []struct {
		name, fetchMode, accept, query string
		status                         int
	}{
		{"browser navigation", "navigate", "", "state=fixture", http.StatusSeeOther},
		{"browser without fetch metadata", "", "text/html,application/xhtml+xml,*/*;q=0.8", "state=fixture", http.StatusSeeOther},
		{"API client", "", "application/json", "state=fixture", http.StatusCreated},
		{"API client rejects HTML", "", "application/json, text/html;q=0", "state=fixture", http.StatusCreated},
		{"API client rejects UTF-8 HTML", "", "text/html;charset=iso-8859-1, application/json;q=0.9", "state=fixture", http.StatusCreated},
		{"browser explicitly accepts UTF-8 HTML", "", "text/html;charset=UTF-8, application/json;q=0.9", "state=fixture", http.StatusSeeOther},
		{"specific HTML rejection overrides generic acceptance", "", "text/html;charset=UTF-8;q=0, text/html, application/json;q=0.5", "state=fixture", http.StatusCreated},
		{"specific HTML acceptance overrides generic rejection", "", "text/html;q=0, text/html;charset=UTF-8, application/json;q=0.5", "state=fixture", http.StatusSeeOther},
		{"API client prefers JSON", "", "text/html;q=0.5, application/json", "state=fixture", http.StatusCreated},
		{"API client prefers applications", "", "application/*, text/html;q=0.1", "state=fixture", http.StatusCreated},
		{"API client prefers wildcard", "", "*/*, text/html;q=0.1", "state=fixture", http.StatusCreated},
		{"browser prefers HTML to explicit JSON", "", "*/*, application/json;q=0.1, text/html;q=0.5", "state=fixture", http.StatusSeeOther},
		{"script request", "cors", "text/html", "state=fixture", http.StatusCreated},
		{"amoMarket install", "navigate", "text/html", "from_widget=1", http.StatusCreated},
	} {
		t.Run(test.name, func(t *testing.T) {
			h := testHandler(fakeFlow{
				callback: func(context.Context, string, string, string) (InstallationResult, error) {
					return result, nil
				},
				install: func(context.Context, string, string, string) (InstallationResult, error) {
					return InstallationResult{ID: result.ID, AccountID: result.AccountID, Status: result.Status}, nil
				},
			}, nil)
			req := httptest.NewRequest(http.MethodGet, "/oauth/amocrm/callback?code=fixture&referer=tenant.amocrm.ru&"+test.query, nil)
			req.Header.Set("Sec-Fetch-Mode", test.fetchMode)
			req.Header.Set("Accept", test.accept)
			w := httptest.NewRecorder()
			h.Callback(w, req)
			if w.Code != test.status {
				t.Fatalf("status = %d, want %d: %s", w.Code, test.status, w.Body.String())
			}
			if test.status == http.StatusSeeOther {
				if w.Header().Get("Location") != widgetURL ||
					w.Header().Get("Cache-Control") != "no-store" || w.Header().Get("Referrer-Policy") != "no-referrer" {
					t.Fatalf("unexpected redirect headers: %v", w.Header())
				}
			} else if w.Header().Get("Location") != "" || strings.Contains(w.Body.String(), widgetURL) {
				t.Fatalf("redirect leaked into the JSON response: headers=%v body=%s", w.Header(), w.Body.String())
			}
		})
	}
}

func TestCallbackDeniedConsumesStateAndUsesGenericEnvelope(t *testing.T) {
	consumed := ""
	h := testHandler(fakeFlow{}, func(_ context.Context, state string) { consumed = state })
	w := requestIDRecorder()
	h.Callback(w, httptest.NewRequest(http.MethodGet, "/oauth/amocrm/callback?state=once&error=access_denied", nil))
	if consumed != "once" || w.Code != http.StatusBadRequest {
		t.Fatalf("denied: consumed=%q status=%d", consumed, w.Code)
	}
	code, message, _, retryable := decodeOAuthError(t, w.Body.Bytes())
	if code != "invalid_argument" || message != "authorization failed" || retryable || strings.Contains(w.Body.String(), "access_denied") {
		t.Fatalf("denied envelope=%s", w.Body.String())
	}
}

func TestCallbackRejectsOversizedStateWithoutConsume(t *testing.T) {
	called := false
	consumed := false
	h := testHandler(fakeFlow{callback: func(context.Context, string, string, string) (InstallationResult, error) {
		called = true
		return InstallationResult{}, nil
	}}, func(context.Context, string) { consumed = true })
	w := requestIDRecorder()
	h.Callback(w, httptest.NewRequest(http.MethodGet, "/oauth/amocrm/callback?state="+strings.Repeat("s", maxOAuthState+1)+"&code=x", nil))
	if called || consumed || w.Code != http.StatusBadRequest {
		t.Fatalf("oversized state: called=%t consumed=%t status=%d", called, consumed, w.Code)
	}
}

func TestLimiterHidesIntegrationExistenceOnStartAndCallback(t *testing.T) {
	flow := fakeFlow{
		start: func(_ context.Context, code, _ string) (string, error) {
			if code == "known" {
				return "https://www.amocrm.ru/oauth?state=y", nil
			}
			return "", ErrIntegrationNotFound
		},
		callback: func(_ context.Context, state, _, _ string) (InstallationResult, error) {
			if state == "known" {
				return InstallationResult{AccountID: 1, Status: "active"}, nil
			}
			return InstallationResult{}, ErrInvalidState
		},
	}
	h := testHandler(flow, nil)
	limiter, err := oauthlimit.New(oauthlimit.Config{
		IPRate: 1, IPBurst: 1, IdentityRate: 1, IdentityBurst: 1,
		InactiveTTL: 10 * time.Second, MaxEntries: 100,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	start := limiter.MiddlewareWithRejection(http.HandlerFunc(h.Start), RateLimited)
	knownStart := httptest.NewRequest(http.MethodGet, "/oauth/amocrm/start?integration_code=known", nil)
	knownStart.RemoteAddr = "203.0.113.10:1"
	w := requestIDRecorder()
	start.ServeHTTP(w, knownStart)
	if w.Code != http.StatusFound {
		t.Fatalf("unlimited start: %d %s", w.Code, w.Body.String())
	}
	var startBodies []string
	for _, code := range []string{"known", "unknown"} {
		req := httptest.NewRequest(http.MethodGet, "/oauth/amocrm/start?integration_code="+code, nil)
		req.RemoteAddr = "203.0.113.10:1"
		rec := requestIDRecorder()
		start.ServeHTTP(rec, req)
		if rec.Code != http.StatusTooManyRequests {
			t.Fatalf("start %s status=%d body=%s", code, rec.Code, rec.Body.String())
		}
		gotCode, message, _, retryable := decodeOAuthError(t, rec.Body.Bytes())
		if gotCode != "rate_limited" || message != "rate limited" || !retryable || strings.Contains(rec.Body.String(), code) {
			t.Fatalf("start limited envelope=%s", rec.Body.String())
		}
		startBodies = append(startBodies, rec.Body.String())
	}
	if startBodies[0] != startBodies[1] {
		t.Fatalf("start 429 bodies differ: %q vs %q", startBodies[0], startBodies[1])
	}

	limiter, err = oauthlimit.New(oauthlimit.Config{
		IPRate: 1, IPBurst: 1, IdentityRate: 1, IdentityBurst: 1,
		InactiveTTL: 10 * time.Second, MaxEntries: 100,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	callback := limiter.MiddlewareWithRejection(http.HandlerFunc(h.Callback), RateLimited)
	knownCallback := httptest.NewRequest(http.MethodGet, "/oauth/amocrm/callback?state=known&code=x&referer=https://example.amocrm.ru", nil)
	knownCallback.RemoteAddr = "198.51.100.9:1"
	w = requestIDRecorder()
	callback.ServeHTTP(w, knownCallback)
	if w.Code != http.StatusCreated {
		t.Fatalf("unlimited callback: %d %s", w.Code, w.Body.String())
	}
	knownCallback.Header.Set("Accept", "text/html")
	limited := requestIDRecorder()
	callback.ServeHTTP(limited, knownCallback)
	if limited.Code != 429 || limited.Header().Get("Retry-After") != "1" || !strings.Contains(limited.Body.String(), "Слишком много попыток подключения") || !strings.Contains(limited.Body.String(), "1 с") {
		t.Fatalf("browser 429: %d %s", limited.Code, limited.Body.String())
	}
	var callbackBodies []string
	for _, state := range []string{"known", "unknown"} {
		req := httptest.NewRequest(http.MethodGet, "/oauth/amocrm/callback?state="+state+"&code=x&referer=https://example.amocrm.ru", nil)
		req.RemoteAddr = "198.51.100.9:1"
		rec := requestIDRecorder()
		callback.ServeHTTP(rec, req)
		if rec.Code != http.StatusTooManyRequests {
			t.Fatalf("callback %s status=%d body=%s", state, rec.Code, rec.Body.String())
		}
		callbackBodies = append(callbackBodies, rec.Body.String())
	}
	if callbackBodies[0] != callbackBodies[1] {
		t.Fatalf("callback 429 bodies differ: %q vs %q", callbackBodies[0], callbackBodies[1])
	}
}

func TestCallbackRoutesStatelessWidgetInstallToInstallFlow(t *testing.T) {
	installationID := uuid.New()
	var installs int
	h := testHandler(fakeFlow{
		callback: func(context.Context, string, string, string) (InstallationResult, error) {
			t.Fatal("widget install must not use the state flow")
			return InstallationResult{}, nil
		},
		install: func(_ context.Context, clientID, code, referer string) (InstallationResult, error) {
			installs++
			if clientID != "6f0b5a3e-0000-4000-8000-000000000001" || code != "install-code" || referer != "example.amocrm.ru" {
				t.Fatalf("install args %q %q %q", clientID, code, referer)
			}
			return InstallationResult{ID: installationID, AccountID: 7, Status: "active"}, nil
		},
	}, nil)
	w := requestIDRecorder()
	h.Callback(w, httptest.NewRequest(http.MethodGet, "/oauth/amocrm/callback?code=install-code&referer=example.amocrm.ru&platform=1&client_id=6f0b5a3e-0000-4000-8000-000000000001&from_widget=1", nil))
	if w.Code != http.StatusCreated || installs != 1 || !strings.Contains(w.Body.String(), installationID.String()) {
		t.Fatalf("status=%d installs=%d body=%s", w.Code, installs, w.Body.String())
	}

	h = testHandler(fakeFlow{install: func(context.Context, string, string, string) (InstallationResult, error) {
		return InstallationResult{}, ErrInvalidState
	}}, nil)
	w = requestIDRecorder()
	h.Callback(w, httptest.NewRequest(http.MethodGet, "/oauth/amocrm/callback?code=used&referer=example.amocrm.ru&client_id=x&from_widget=1", nil))
	if code, _, _, retryable := decodeOAuthError(t, w.Body.Bytes()); w.Code != http.StatusBadRequest || code != "invalid_argument" || retryable {
		t.Fatalf("replayed install status=%d body=%s", w.Code, w.Body.String())
	}
}

func TestCallbackStillRequiresStateOutsideWidgetInstall(t *testing.T) {
	var states []string
	h := testHandler(fakeFlow{
		callback: func(_ context.Context, state, _, _ string) (InstallationResult, error) {
			states = append(states, state)
			return InstallationResult{}, ErrInvalidState
		},
		install: func(context.Context, string, string, string) (InstallationResult, error) {
			t.Fatal("only from_widget callbacks without state may skip state")
			return InstallationResult{}, nil
		},
	}, nil)
	for _, query := range []string{
		"code=x&referer=example.amocrm.ru&client_id=c",
		"state=forged&code=x&referer=example.amocrm.ru&client_id=c&from_widget=1",
	} {
		w := requestIDRecorder()
		h.Callback(w, httptest.NewRequest(http.MethodGet, "/oauth/amocrm/callback?"+query, nil))
		if w.Code != http.StatusBadRequest {
			t.Fatalf("%s status=%d", query, w.Code)
		}
	}
	if len(states) != 2 || states[0] != "" || states[1] != "forged" {
		t.Fatalf("state flow calls = %q", states)
	}
}

func TestCallbackRejectsOversizedClientIDWithoutFlow(t *testing.T) {
	h := testHandler(fakeFlow{install: func(context.Context, string, string, string) (InstallationResult, error) {
		t.Fatal("oversized client_id reached install flow")
		return InstallationResult{}, nil
	}}, nil)
	w := requestIDRecorder()
	h.Callback(w, httptest.NewRequest(http.MethodGet, "/oauth/amocrm/callback?code=x&from_widget=1&client_id="+strings.Repeat("c", maxClientID+1), nil))
	if w.Code != http.StatusBadRequest {
		t.Fatalf("status=%d", w.Code)
	}
}

func TestInstallCapacityHTTPIsRetryableBeforeClaim(t *testing.T) {
	h := testHandler(fakeFlow{install: func(context.Context, string, string, string) (InstallationResult, error) {
		return InstallationResult{}, withCallbackOutcome(errInstallCapacity, callbackRepeatable)
	}}, nil)
	w := requestIDRecorder()
	h.Callback(w, httptest.NewRequest("GET", "/oauth/amocrm/callback?from_widget=1&client_id=client&code=x&referer=fixture.amocrm.ru", nil))
	code, _, _, retryable := decodeOAuthError(t, w.Body.Bytes())
	if w.Code != 429 || w.Header().Get("Retry-After") != "1" || code != "rate_limited" || !retryable {
		t.Fatalf("capacity response=%d %s %s", w.Code, w.Header(), w.Body)
	}
}

func TestCallbackUnclassifiedFailureRequiresRestart(t *testing.T) {
	for _, query := range []string{
		"state=once&code=code&referer=fixture.amocrm.ru",
		"from_widget=1&client_id=client&code=code&referer=fixture.amocrm.ru",
	} {
		t.Run(query, func(t *testing.T) {
			failure := func(context.Context, string, string, string) (InstallationResult, error) {
				return InstallationResult{}, context.DeadlineExceeded
			}
			h := testHandler(fakeFlow{callback: failure, install: failure}, nil)
			w := requestIDRecorder()
			h.Callback(w, httptest.NewRequest(http.MethodGet, "/oauth/amocrm/callback?"+query, nil))
			code, message, _, retryable := decodeOAuthError(t, w.Body.Bytes())
			if w.Code != http.StatusBadGateway || code != "unavailable" || retryable || message != "authorization failed; restart authorization" {
				t.Fatalf("ambiguous callback outcome must require restart: status=%d body=%s", w.Code, w.Body)
			}
		})
	}
}

func assertInstallRateLimitHTTP(t *testing.T, service *Service, clientID, code string) {
	t.Helper()
	h := NewHandler(service, slog.New(slog.NewTextHandler(io.Discard, nil)))
	w := requestIDRecorder()
	h.Callback(w, httptest.NewRequest(http.MethodGet, "/oauth/amocrm/callback?from_widget=1&client_id="+clientID+"&code="+code+"&referer=fixture.amocrm.ru", nil))
	gotCode, _, _, retryable := decodeOAuthError(t, w.Body.Bytes())
	if w.Code != http.StatusTooManyRequests || gotCode != "rate_limited" || !retryable || w.Header().Get("Retry-After") != "1" {
		t.Fatalf("preclaim denial status=%d headers=%v body=%s", w.Code, w.Header(), w.Body)
	}
}

func TestArchivedInstallationRejectedOnBothCallbacks(t *testing.T) {
	deny := func(context.Context, string, string, string) (InstallationResult, error) {
		return InstallationResult{}, withCallbackOutcome(ErrProductArchived, callbackConsumed)
	}
	handler := testHandler(fakeFlow{callback: deny, install: deny}, nil)
	for _, query := range []string{"state=state&code=test", "from_widget=1&code=test"} {
		w := requestIDRecorder()
		handler.Callback(w, httptest.NewRequest(http.MethodGet, "/oauth/amocrm/callback?"+query, nil))
		code, _, _, retryable := decodeOAuthError(t, w.Body.Bytes())
		if w.Code != http.StatusForbidden || code != "widget_archived" || retryable {
			t.Fatalf("%s: %d %s", query, w.Code, w.Body.String())
		}
	}
}

func TestPrivateWidgetInstall(t *testing.T) {
	const params = "&code=install&referer=fixture.amocrm.ru&client_id=6f0b5a3e-0000-4000-8000-000000000001"
	for _, state := range []string{"state=false&platform=1", "state=false", "state=false&platform=2", "state=false&platform=1&state=real", "state=false&platform=1&client_id=other", "state=false&platform=1&code=duplicate", "state=real&platform=1", "state=false&platform=1&from_widget=1"} {
		t.Run(state, func(t *testing.T) {
			h := testHandler(fakeFlow{
				scopedInstall: func(private bool) (InstallationResult, error) {
					if !private {
						t.Fatal("missing private install restriction")
					}
					return InstallationResult{}, nil
				},
				callback: func(context.Context, string, string, string) (InstallationResult, error) {
					return InstallationResult{}, ErrInvalidState
				},
			}, nil)
			w := requestIDRecorder()
			h.Callback(w, httptest.NewRequest("GET", "/oauth/amocrm/callback?"+state+params, nil))
			want := http.StatusBadRequest
			if state == "state=false&platform=1" {
				want = http.StatusCreated
			}
			if w.Code != want {
				t.Fatalf("status %d, want %d", w.Code, want)
			}
		})
	}
}
