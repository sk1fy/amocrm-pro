package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/sk1fy/amocrm-pro/internal/oauth"
	"github.com/sk1fy/amocrm-pro/internal/oauthlimit"
	"github.com/sk1fy/amocrm-pro/internal/transport/httpmiddleware"
)

func TestOAuthRoutesNegotiateErrorsBeforeAndAfterAdmission(t *testing.T) {
	for _, path := range []string{"/oauth/amocrm/start?integration_code=", "/oauth/amocrm/callback?state="} {
		t.Run(path, func(t *testing.T) {
			limiter, err := oauthlimit.New(oauthlimit.Config{
				IPRate: 0.01, IPBurst: 1, IdentityRate: 0.01, IdentityBurst: 1, InactiveTTL: 5 * time.Minute, MaxEntries: 100,
			}, nil)
			if err != nil {
				t.Fatal(err)
			}
			router := chi.NewRouter()
			router.Use(httpmiddleware.RequestID)
			// Oversized input fails validation without needing an OAuth store.
			registerOAuthBrowserRoutes(router, &oauth.Handler{}, limiter)
			for _, tc := range []struct {
				accept string
				status int
				want   string
			}{
				{"text/html", 400, "Не удалось подключить виджет"},
				{"text/html", 429, "Слишком много попыток подключения"},
				{"application/json", 429, `"code":"rate_limited"`},
			} {
				req := httptest.NewRequest(http.MethodGet, path+strings.Repeat("secret", 50), nil)
				req.Header.Set("Accept", tc.accept)
				w := httptest.NewRecorder()
				router.ServeHTTP(w, req)
				if w.Code != tc.status || !strings.HasPrefix(w.Header().Get("Content-Type"), tc.accept) || !strings.Contains(w.Body.String(), tc.want) || strings.Contains(w.Body.String(), "secret") {
					t.Fatalf("got %d %v %s", w.Code, w.Header(), w.Body.String())
				}
				if tc.status == 429 && w.Header().Get("Retry-After") == "" {
					t.Fatal("missing Retry-After")
				}
			}
		})
	}
}
