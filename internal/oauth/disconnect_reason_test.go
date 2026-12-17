package oauth

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	wire "github.com/sk1fy/amocrm-pro/internal/platformlifecycle"
)

func TestNormalizeDisconnectHookReason(t *testing.T) {
	for _, test := range []struct {
		query string
		want  string
	}{
		{"", wire.HookReasonMissing},
		{"hook_reason=integration_uninstalled", wire.HookReasonIntegrationUninstalled},
		{"hook_reason=last_admin_user_access_revoked", wire.HookReasonLastAdminUserAccessRevoked},
		{"hook_reason=unknown", wire.HookReasonUnknown},
		{"hook_reason=", wire.HookReasonUnknown},
		{"hook_reason=forged", wire.HookReasonUnknown},
		{"hook_reason=%ff%fe", wire.HookReasonUnknown},
	} {
		q, err := url.ParseQuery(test.query)
		if err != nil {
			t.Fatal(err)
		}
		got, err := normalizeHookReason(q)
		if err != nil || got != test.want {
			t.Fatalf("%q = %q, %v", test.query, got, err)
		}
	}
	q := url.Values{"hook_reason": {"integration_uninstalled", "last_admin_user_access_revoked"}}
	if _, err := normalizeHookReason(q); err == nil {
		t.Fatal("accepted duplicate hook_reason")
	}
	req := httptest.NewRequest(http.MethodGet, "/oauth/amocrm/disconnect?client_uuid=11111111-1111-4111-8111-111111111111&account_id=42&signature="+strings.Repeat("a", 64)+"&hook_reason=a&hook_reason=b", nil)
	w := httptest.NewRecorder()
	NewDisconnectHandler(nil).ServeHTTP(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("duplicate hook_reason status = %d", w.Code)
	}
}
