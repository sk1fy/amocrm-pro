package main

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sk1fy/amocrm-pro/internal/widgetcors"
)

func TestInstallationPreflightWithoutActiveInstallation(t *testing.T) {
	for _, test := range []struct {
		origin, method string
		want           int
	}{
		{"https://new.amocrm.ru", "POST", 204},
		{"https://new.kommo.com", "POST", 204},
		{"https://new.amocrm.ru.evil.test", "POST", 403},
		{"http://new.amocrm.ru", "POST", 403},
		{"https://new.amocrm.ru", "DELETE", 403},
	} {
		h := widgetcors.MethodMiddleware(amoCRMConnectionOrigins{}, http.MethodPost)(http.NotFoundHandler())
		r := httptest.NewRequest(http.MethodOptions, widgetAccountLicensePath, nil)
		r.Header.Set("Origin", test.origin)
		r.Header.Set("Access-Control-Request-Method", test.method)
		r.Header.Set("Access-Control-Request-Headers", "content-type,x-auth-token")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code == 204 && (w.Header().Get("Access-Control-Allow-Origin") != test.origin || w.Header().Get("Access-Control-Allow-Methods") != "POST" || w.Header().Get("Access-Control-Allow-Headers") == "") {
			t.Errorf("missing CORS headers %v", w.Header())
		}
		if w.Code != test.want {
			t.Errorf("%s %s: got %d", test.origin, test.method, w.Code)
		}
	}
}
