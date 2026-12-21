package oauth

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sk1fy/amocrm-pro/internal/integration/amocrm"
	"github.com/sk1fy/amocrm-pro/internal/serviceapi"
)

func TestCallbackBrowserFailure(t *testing.T) {
	for _, tc := range []struct {
		name, stage string
		cause       error
		want        string
	}{
		{"gateway payment", "account", &serviceapi.Error{Code: serviceapi.PermissionDenied, ProviderStatus: 402, Message: "sensitive"}, "Проверьте лицензию"},
		{"direct payment", "account", &amocrm.APIError{StatusCode: 402}, "Проверьте лицензию"},
		{"forbidden", "account", &serviceapi.Error{Code: serviceapi.PermissionDenied, ProviderStatus: 403}, "права"},
		{"legacy gateway", "account", &serviceapi.Error{Code: serviceapi.PermissionDenied}, "Не удалось получить данные"},
		{"rate limited", "account", &amocrm.APIError{StatusCode: 429}, "Слишком много попыток подключения"},
		{"exchange limit", "exchange", &amocrm.APIError{StatusCode: 429, Category: amocrm.OAuthCategoryRateLimited, RetryAfter: 30 * time.Second}, "Подождите 30 с"},
		{"remote limit", "account", &serviceapi.Error{ProviderStatus: 429, RetryAfter: 9 * time.Second}, "Подождите 9 с"},
		{"unauthorized", "account", &serviceapi.Error{ProviderStatus: 401}, "Не удалось подтвердить доступ к amoCRM"},
		{"exchange unauthorized", "exchange", &amocrm.APIError{StatusCode: 401}, "Не удалось подключить виджет"},
		{"invalid client", "exchange", &amocrm.APIError{StatusCode: 401, Category: amocrm.OAuthCategoryInvalidClient}, "Не удалось авторизовать виджет"},
		{"timeout", "account", context.DeadlineExceeded, "Время ожидания ответа истекло"},
		{"rpc timeout", "account", &serviceapi.Error{Code: serviceapi.DeadlineExceeded}, "Время ожидания ответа истекло"},
		{"http timeout", "exchange", &amocrm.APIError{StatusCode: 408}, "Время ожидания ответа истекло"},
		{"provider unavailable", "account", &serviceapi.Error{ProviderStatus: 503}, "amoCRM временно недоступна"},
		{"exchange unavailable", "exchange", &amocrm.APIError{StatusCode: 500}, "amoCRM временно недоступна"},
		{"exchange", "exchange", &amocrm.APIError{StatusCode: 402}, "Не удалось подключить"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			failure := func(context.Context, string, string, string) (InstallationResult, error) {
				return InstallationResult{}, withCallbackOutcome(callbackStageError{stage: tc.stage, cause: tc.cause}, callbackConsumed)
			}
			h := testHandler(fakeFlow{callback: failure, install: failure}, nil)
			var logs strings.Builder
			h.logger = slog.New(slog.NewTextHandler(&logs, nil))
			for _, query := range []string{"state=sensitive", "from_widget=1&client_id=sensitive"} {
				r := httptest.NewRequest(http.MethodGet, "/oauth/amocrm/callback?"+query+"&code=sensitive&referer=sensitive.amocrm.ru", nil)
				r.Header.Set("Sec-Fetch-Mode", "navigate")
				w := requestIDRecorder()
				h.Callback(w, r)
				body := w.Body.String()
				if w.Code != 502 || w.Header().Get("Content-Type") != "text/html; charset=utf-8" || w.Header().Get("Cache-Control") != "no-store" || w.Header().Get("Referrer-Policy") != "no-referrer" || !strings.Contains(body, tc.want) || strings.Contains(body, w.Header().Get("X-Request-ID")) {
					t.Fatalf("unexpected page %d %v %s", w.Code, w.Header(), body)
				}
				if strings.Contains(body+logs.String(), "sensitive") || strings.Contains(body, "provider_") || strings.Contains(body, "обратитесь к нам или к партнёру amoCRM") != strings.Contains(tc.want, "лицензию") {
					t.Fatalf("unsafe or incorrect response: %s logs=%s", body, logs.String())
				}
				if tc.name == "gateway payment" && !strings.Contains(logs.String(), "provider_status=402") {
					t.Fatal(logs.String())
				}
			}
		})
	}
}

func TestPaymentFailureKeepsAPIContract(t *testing.T) {
	h := testHandler(fakeFlow{callback: func(context.Context, string, string, string) (InstallationResult, error) {
		return InstallationResult{}, callbackStageError{stage: "account", cause: &serviceapi.Error{ProviderStatus: 402}}
	}}, nil)
	r := httptest.NewRequest(http.MethodGet, "/oauth/amocrm/callback?state=once", nil)
	r.Header.Set("Accept", "application/json")
	w := requestIDRecorder()
	h.Callback(w, r)
	code, _, _, retryable := decodeOAuthError(t, w.Body.Bytes())
	if w.Code != 502 || code != "unavailable" || retryable || !strings.Contains(w.Body.String(), "provider_account_unavailable") || strings.Contains(w.Body.String(), "402") {
		t.Fatal(w.Body.String())
	}
}
