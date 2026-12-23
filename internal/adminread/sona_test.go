package adminread

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/sk1fy/amocrm-pro/internal/sona"
)

type testSonaDiagnostics struct {
	account int64
	status  sona.Diagnostics
	err     error
}

func (d *testSonaDiagnostics) Diagnostics(_ context.Context, account int64) (sona.Diagnostics, error) {
	d.account = account
	return d.status, d.err
}

func TestSonaDiagnostics(t *testing.T) {
	router := chi.NewRouter()
	source := &testSonaDiagnostics{status: sona.Diagnostics{ProductCode: sona.ProductCode, Enabled: true, Rejected: 2}}
	Register(router, Dependencies{Token: testAdminToken, Sona: source})
	const global = "/admin/v1/external-widgets"
	const account = "/admin/v1/accounts/4747/external-widgets"
	anon := httptest.NewRecorder()
	router.ServeHTTP(anon, httptest.NewRequest(http.MethodGet, global, nil))
	if anon.Code != http.StatusUnauthorized {
		t.Fatal("anonymous access to diagnostics")
	}
	for _, path := range []string{global + "?raw=1", "/admin/v1/accounts/0/external-widgets", account + "?x=1"} {
		if w := adminGET(t, router, path); w.Code != http.StatusBadRequest {
			t.Errorf("invalid request: %d", w.Code)
		}
	}
	w := adminGET(t, router, global)
	if w.Code != 200 || source.account != 0 || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("status=%d", w.Code)
	}
	var result struct{ Items []sona.Diagnostics }
	decodeJSON(t, w, &result)
	if len(result.Items) != 1 || result.Items[0] != source.status {
		t.Fatal("invalid global diagnostics")
	}
	w = adminGET(t, router, account)
	if w.Code != 200 || source.account != 4747 || strings.TrimSpace(w.Body.String()) != `{"items":[]}` {
		t.Fatal("missing link must not expose external receiver")
	}
	now, version := time.Now().UTC(), "1.0.7"
	source.status.LastReceivedAt = &now
	source.status.WidgetVersion = &version
	w = adminGET(t, router, account)
	decodeJSON(t, w, &result)
	if len(result.Items) != 1 || result.Items[0].LastReceivedAt == nil || !result.Items[0].LastReceivedAt.Equal(now) {
		t.Fatal("missing last observation")
	}
	assertNoSecretJSONKeys(t, w.Body.Bytes())
	source.err = errors.New("private upstream failure")
	if w = adminGET(t, router, account); w.Code != 503 || strings.Contains(w.Body.String(), "private upstream") {
		t.Fatal("expected a safe unavailable response")
	}
}
