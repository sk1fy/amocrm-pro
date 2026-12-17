package productplatform

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestManagerLifecycleProjection(t *testing.T) {
	const header = "X-Platform-Widget-Lifecycle"
	for _, tc := range []struct {
		name    string
		grant   bool
		headers []string
		enabled bool
	}{
		{"old BFF", true, nil, false},
		{"new BFF", true, []string{"1"}, true},
		{"duplicate header", true, []string{"1", "1"}, false},
		{"without client permission", false, []string{"1"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/", nil)
			for _, value := range tc.headers {
				req.Header.Add(header, value)
			}
			env := managerEnvelope{Actor: managerActor{Grants: map[string]bool{"clients.read": tc.grant}}}
			w := httptest.NewRecorder()
			receipt := managerOutcome{status: http.StatusOK, body: []byte(`{"account_id":"fixture","widget_license":{"source":"widget"},"free_widget_profile":{},"license":{"observed_at":"2026-12-17T09:00:00Z"}}`)}
			writeManagerLifecycleOutcome(w, req, env, receipt)
			var fields map[string]json.RawMessage
			if json.Unmarshal(w.Body.Bytes(), &fields) != nil || (fields["widget_license"] != nil) != tc.enabled ||
				(fields["free_widget_profile"] != nil) != tc.enabled || fields["license"] == nil {
				t.Fatalf("unexpected account projection %s", w.Body.Bytes())
			}
			now := time.Now().UTC()
			page := installationPage{Items: []managerInstallation{{LastConnectedAt: now, InstalledAt: now, ObservedAt: now}}}
			w = httptest.NewRecorder()
			writeManagerInstallations(w, req, env, page)
			var list struct {
				Items []map[string]json.RawMessage `json:"items"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &list); err != nil || len(list.Items) != 1 {
				t.Fatal("invalid installation list")
			}
			row := list.Items[0]
			if row["installed_at"] == nil || row["removed_at"] == nil || (row["disconnect"] != nil) != tc.enabled ||
				(row["last_connected_at"] != nil) != tc.enabled || (row["reinstall_count"] != nil) != tc.enabled {
				t.Fatalf("unexpected installation projection %s", w.Body.Bytes())
			}
			page.Items[0].ObservedAt = time.Time{}
			list.Items = nil
			w = httptest.NewRecorder()
			writeManagerInstallations(w, req, env, page)
			if err := json.Unmarshal(w.Body.Bytes(), &list); err != nil || len(list.Items) != 1 {
				t.Fatal("invalid snapshot")
			}
			if list.Items[0]["observed_at"] != nil || list.Items[0]["reinstall_count"] != nil {
				t.Fatal("legacy snapshot invented an observation")
			}
		})
	}
}
