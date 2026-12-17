package amocrm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
)

func widgetCheckClient(t *testing.T, handler http.HandlerFunc) *OAuthClient {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	client := NewOAuthClient(server.Client())
	client.resolveAccount = func(string) (*url.URL, error) { return url.Parse(server.URL) }
	return client
}

func TestCheckWidgetClassifiesExplicitStates(t *testing.T) {
	const clientID = "11111111-1111-4111-8111-111111111111"
	tests := []struct {
		name, body string
		state      WidgetState
		reason     string
	}{
		{"active", `{"_embedded":{"widgets":[{"client_uuid":"` + clientID + `","version":"2.0.1","is_active_in_account":true}]}}`, WidgetStateActive, "active_true"},
		{"explicit false", `{"_embedded":{"widgets":[{"client_uuid":"` + clientID + `","version":"2.0.1","is_active_in_account":false}]}}`, WidgetStateInactive, "active_false"},
		{"false without version is still explicit", `{"_embedded":{"widgets":[{"client_uuid":"` + clientID + `","is_active_in_account":false}]}}`, WidgetStateInactive, "active_false"},
		{"missing active", `{"_embedded":{"widgets":[{"client_uuid":"` + clientID + `","version":"2.0.1"}]}}`, WidgetStateUnknown, "active_field_missing"},
		{"null active", `{"_embedded":{"widgets":[{"client_uuid":"` + clientID + `","version":"2.0.1","is_active_in_account":null}]}}`, WidgetStateUnknown, "active_field_missing"},
		{"empty version is not required", `{"_embedded":{"widgets":[{"client_uuid":"` + clientID + `","version":" ","is_active_in_account":true}]}}`, WidgetStateActive, "active_true"},
		{"missing version is not required", `{"_embedded":{"widgets":[{"client_uuid":"` + clientID + `","is_active_in_account":true}]}}`, WidgetStateActive, "active_true"},
		{"null version is not required", `{"_embedded":{"widgets":[{"client_uuid":"` + clientID + `","version":null,"is_active_in_account":true}]}}`, WidgetStateActive, "active_true"},
		{"numeric version is accepted", `{"_embedded":{"widgets":[{"client_uuid":"` + clientID + `","version":123456789012345678901234567890,"is_active_in_account":true}]}}`, WidgetStateActive, "active_true"},
		{"unrelated malformed fields do not fail page", `{"_embedded":{"widgets":[{"client_uuid":"` + clientID + `","version":2,"is_active_in_account":false,"extra":{"broken":true}},{"version":{"nested":1},"client_uuid":null,"is_active_in_account":null}]}}`, WidgetStateInactive, "active_false"},
		{"string false is not a boolean", `{"_embedded":{"widgets":[{"client_uuid":"` + clientID + `","is_active_in_account":"false"}]}}`, WidgetStateUnknown, "active_field_missing"},
		{"absent row", `{"_embedded":{"widgets":[{"client_uuid":"22222222-2222-4222-8222-222222222222","version":"1","is_active_in_account":false}]}}`, WidgetStateUnknown, "widget_row_absent"},
		{"different case is not exact", `{"_embedded":{"widgets":[{"client_uuid":"11111111-1111-4111-8111-11111111111A","version":"1","is_active_in_account":false}]}}`, WidgetStateUnknown, "widget_row_absent"},
		{"duplicate rows", `{"_embedded":{"widgets":[{"client_uuid":"` + clientID + `","version":"1","is_active_in_account":true},{"client_uuid":"` + clientID + `","version":"1","is_active_in_account":true}]}}`, WidgetStateUnknown, "duplicate_client_uuid"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			client := widgetCheckClient(t, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/api/v4/widgets" || r.Header.Get("Authorization") != "Bearer fixture-token" {
					t.Fatalf("unexpected request %s %q", r.URL.RequestURI(), r.Header.Get("Authorization"))
				}
				_, _ = fmt.Fprint(w, test.body)
			})
			check, err := client.CheckWidget(context.Background(), "fixture.amocrm.test", "fixture-token", clientID)
			if err != nil || check.State != test.state || check.Reason != test.reason {
				t.Fatalf("check = %+v, %v", check, err)
			}
		})
	}
}

func TestCheckWidgetRequiresCompletePagination(t *testing.T) {
	const clientID = "11111111-1111-4111-8111-111111111111"
	for _, test := range []struct {
		name     string
		response func(page int) string
		wantErr  bool
	}{
		{"two pages", func(page int) string {
			if page == 1 {
				return `{"_links":{"next":{"href":"https://ignored.example.test"}},"_embedded":{"widgets":[{"client_uuid":"other","version":"1","is_active_in_account":true}]}}`
			}
			return `{"_embedded":{"widgets":[{"client_uuid":"` + clientID + `","version":"1.2.3","is_active_in_account":true}]}}`
		}, false},
		{"missing widgets", func(int) string { return `{"_embedded":{}}` }, true},
		{"missing next page", func(int) string {
			return `{"_page":1,"_page_count":2,"_total_items":2,"_embedded":{"widgets":[{"client_uuid":"` + clientID + `","version":"1","is_active_in_account":false}]}}`
		}, true},
		{"inconsistent total", func(page int) string {
			if page == 1 {
				return `{"_page":1,"_page_count":2,"_total_items":2,"_links":{"next":{"href":"next"}},"_embedded":{"widgets":[{"client_uuid":"` + clientID + `","version":"1","is_active_in_account":false}]}}`
			}
			return `{"_page":2,"_page_count":2,"_total_items":3,"_embedded":{"widgets":[{"client_uuid":"other","version":"1","is_active_in_account":true}]}}`
		}, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			client := widgetCheckClient(t, func(w http.ResponseWriter, r *http.Request) {
				page, _ := strconv.Atoi(r.URL.Query().Get("page"))
				_, _ = fmt.Fprint(w, test.response(page))
			})
			check, err := client.CheckWidget(context.Background(), "fixture.amocrm.test", "fixture-token", clientID)
			if test.wantErr {
				if !errors.Is(err, ErrIncompleteResponse) || check.State != WidgetStateUnknown {
					t.Fatalf("incomplete response = %+v, %v", check, err)
				}
				return
			}
			if err != nil || check.State != WidgetStateActive || check.Version != "1.2.3" {
				t.Fatalf("complete pages = %+v, %v", check, err)
			}
		})
	}
}

func widgetRowsJSON(count int, extra func(index int) string) string {
	var b strings.Builder
	b.WriteByte('[')
	for i := 0; i < count; i++ {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(extra(i))
	}
	b.WriteByte(']')
	return b.String()
}

func TestCheckWidgetHandlesFullPagesNumericVersionsAndNullableFields(t *testing.T) {
	const absentID = "11111111-1111-4111-8111-111111111111"
	const presentID = "22222222-2222-4222-8222-222222222222"
	pages := func(target string, active bool, versionRaw string) (string, string) {
		firstRows := widgetRowsJSON(250, func(i int) string {
			if i == 0 {
				return `{"client_uuid":null,"version":null,"is_active_in_account":null,"unrelated":{"x":1}}`
			}
			return fmt.Sprintf(`{"client_uuid":"other-%d","version":%d,"is_active_in_account":false}`, i, i)
		})
		secondRows := widgetRowsJSON(248, func(i int) string {
			if i == 0 && target != "" {
				return fmt.Sprintf(`{"client_uuid":%q,"version":%s,"is_active_in_account":%t}`, target, versionRaw, active)
			}
			return fmt.Sprintf(`{"client_uuid":"tail-%d","version":null,"is_active_in_account":null}`, i)
		})
		first := `{"_page":1,"_links":{"next":{"href":"https://ignored.example.test/arbitrary"}},"_embedded":{"widgets":` + firstRows + `}}`
		second := `{"_page":2,"_links":{"prev":{"href":"https://ignored.example.test/prev"}},"_embedded":{"widgets":` + secondRows + `}}`
		return first, second
	}
	t.Run("absent row across 250+248 pages", func(t *testing.T) {
		first, second := pages("", false, "")
		calls := 0
		client := widgetCheckClient(t, func(w http.ResponseWriter, r *http.Request) {
			calls++
			if r.URL.Path != "/api/v4/widgets" || r.URL.Query().Get("limit") != "250" {
				t.Fatalf("unexpected request %s", r.URL.RequestURI())
			}
			switch r.URL.Query().Get("page") {
			case "1":
				_, _ = fmt.Fprint(w, first)
			case "2":
				_, _ = fmt.Fprint(w, second)
			default:
				t.Fatalf("unexpected page %s", r.URL.Query().Get("page"))
			}
		})
		check, err := client.CheckWidget(context.Background(), "fixture.amocrm.test", "fixture-token", absentID)
		if err != nil || calls != 2 || check.State != WidgetStateUnknown || check.Reason != "widget_row_absent" || check.Category != WidgetCategoryRowAbsent {
			t.Fatalf("absent check = %+v calls=%d err=%v", check, calls, err)
		}
	})
	t.Run("explicit true on second page with large numeric version", func(t *testing.T) {
		const numeric = "123456789012345678901234567890"
		first, second := pages(presentID, true, numeric)
		client := widgetCheckClient(t, func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Query().Get("page") == "1" {
				_, _ = fmt.Fprint(w, first)
				return
			}
			_, _ = fmt.Fprint(w, second)
		})
		check, err := client.CheckWidget(context.Background(), "fixture.amocrm.test", "fixture-token", presentID)
		if err != nil || check.State != WidgetStateActive || check.Version != numeric || check.Reason != "active_true" {
			t.Fatalf("active numeric check = %+v err=%v", check, err)
		}
	})
	t.Run("explicit false on second page with null version", func(t *testing.T) {
		first, second := pages(presentID, false, "null")
		client := widgetCheckClient(t, func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Query().Get("page") == "1" {
				_, _ = fmt.Fprint(w, first)
				return
			}
			_, _ = fmt.Fprint(w, second)
		})
		check, err := client.CheckWidget(context.Background(), "fixture.amocrm.test", "fixture-token", presentID)
		if err != nil || check.State != WidgetStateInactive || check.Reason != "active_false" {
			t.Fatalf("inactive numeric check = %+v err=%v", check, err)
		}
	})
	t.Run("null active on second page remains unknown", func(t *testing.T) {
		first, second := pages(presentID, false, "7")
		second = strings.Replace(second, `"is_active_in_account":false`, `"is_active_in_account":null`, 1)
		client := widgetCheckClient(t, func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Query().Get("page") == "1" {
				_, _ = fmt.Fprint(w, first)
				return
			}
			_, _ = fmt.Fprint(w, second)
		})
		check, err := client.CheckWidget(context.Background(), "fixture.amocrm.test", "fixture-token", presentID)
		if err != nil || check.State != WidgetStateUnknown || check.Reason != "active_field_missing" {
			t.Fatalf("null active check = %+v err=%v", check, err)
		}
	})
}

type failingRoundTripper func(*http.Request) (*http.Response, error)

func (f failingRoundTripper) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestCheckWidgetSafeDiagnosticCategories(t *testing.T) {
	t.Run("transport", func(t *testing.T) {
		client := NewOAuthClient(&http.Client{Transport: failingRoundTripper(func(*http.Request) (*http.Response, error) {
			return nil, errors.New("fixture network failure with secret-canary")
		})})
		client.resolveAccount = func(string) (*url.URL, error) { return url.Parse("https://fixture.amocrm.test") }
		check, err := client.CheckWidget(context.Background(), "fixture.amocrm.test", "fixture-token", "11111111-1111-4111-8111-111111111111")
		if check.State != WidgetStateUnknown || check.Reason != "transport_error" || check.Category != WidgetCategoryTransport ||
			!errors.Is(err, ErrTransport) || strings.Contains(err.Error(), "secret-canary") {
			t.Fatalf("transport check = %+v err=%v", check, err)
		}
	})
	for _, status := range []int{http.StatusForbidden, http.StatusNotFound, http.StatusInternalServerError} {
		t.Run("http "+strconv.Itoa(status), func(t *testing.T) {
			client := widgetCheckClient(t, func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(status)
				_, _ = fmt.Fprint(w, `{"secret":"fixture-secret-canary"}`)
			})
			check, err := client.CheckWidget(context.Background(), "fixture.amocrm.test", "fixture-token", "11111111-1111-4111-8111-111111111111")
			var apiErr *APIError
			if check.State != WidgetStateUnknown || check.Reason != "provider_error" || check.Category != WidgetCategoryHTTPError ||
				!errors.As(err, &apiErr) || apiErr.StatusCode != status || apiErr.Operation != "widgets" ||
				strings.Contains(err.Error(), "fixture-secret-canary") || strings.Contains(err.Error(), "fixture.amocrm.test") {
				t.Fatalf("http check = %+v err=%#v", check, err)
			}
		})
	}
	t.Run("invalid json", func(t *testing.T) {
		client := widgetCheckClient(t, func(w http.ResponseWriter, _ *http.Request) {
			_, _ = fmt.Fprint(w, `{"_embedded":{"widgets":[`)
		})
		check, err := client.CheckWidget(context.Background(), "fixture.amocrm.test", "fixture-token", "11111111-1111-4111-8111-111111111111")
		if check.State != WidgetStateUnknown || check.Reason != "invalid_response" || check.Category != WidgetCategoryJSON || !errors.Is(err, ErrIncompleteResponse) {
			t.Fatalf("json check = %+v err=%v", check, err)
		}
	})
	t.Run("incomplete pagination tail", func(t *testing.T) {
		full := widgetRowsJSON(250, func(i int) string {
			return fmt.Sprintf(`{"client_uuid":"other-%d","version":1,"is_active_in_account":true}`, i)
		})
		client := widgetCheckClient(t, func(w http.ResponseWriter, r *http.Request) {
			page, _ := strconv.Atoi(r.URL.Query().Get("page"))
			if page == 1 {
				_, _ = fmt.Fprint(w, `{"_page":1,"_embedded":{"widgets":`+full+`}}`)
				return
			}
			_, _ = fmt.Fprint(w, `{"_page":2,"_embedded":{"widgets":[{"client_uuid":"extra","version":1,"is_active_in_account":true}]}}`)
		})
		check, err := client.CheckWidget(context.Background(), "fixture.amocrm.test", "fixture-token", "11111111-1111-4111-8111-111111111111")
		if check.State != WidgetStateUnknown || check.Reason != "incomplete_response" || check.Category != WidgetCategoryPagination || !errors.Is(err, ErrIncompleteResponse) {
			t.Fatalf("pagination check = %+v err=%v", check, err)
		}
	})
}

func TestOAuthErrorCategoriesAndOperation(t *testing.T) {
	for _, test := range []struct {
		name, body string
		status     int
		category   string
		invalid    bool
	}{
		{"invalid grant", `{"error":"invalid_grant"}`, http.StatusBadRequest, OAuthCategoryInvalidGrant, true},
		{"unauthorized invalid grant", `{"error":"invalid_grant"}`, http.StatusUnauthorized, OAuthCategoryInvalidGrant, true},
		{"invalid client", `{"error":"invalid_client"}`, http.StatusUnauthorized, OAuthCategoryInvalidClient, false},
		{"ambiguous 401", `{"hint":"Token has been revoked"}`, http.StatusUnauthorized, OAuthCategoryAmbiguousUnauthorized, false},
		{"malformed 401", `{"error":"invalid_grant"}{}`, http.StatusUnauthorized, OAuthCategoryAmbiguousUnauthorized, false},
		{"rate limit", `{}`, http.StatusTooManyRequests, OAuthCategoryRateLimited, false},
		{"provider failure", `{"error":"invalid_grant"}`, http.StatusServiceUnavailable, OAuthCategoryTemporary, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			client := widgetCheckClient(t, func(w http.ResponseWriter, _ *http.Request) {
				if test.status == http.StatusTooManyRequests {
					w.Header().Set("Retry-After", "7")
				}
				w.WriteHeader(test.status)
				_, _ = fmt.Fprint(w, test.body)
			})
			_, err := client.Refresh(context.Background(), "fixture.amocrm.test", OAuthCredentials{}, "fixture")
			api, ok := err.(*APIError)
			if !ok || api.StatusCode != test.status || api.Category != test.category ||
				api.InvalidRefreshToken != test.invalid || api.Operation != "refresh" {
				t.Fatalf("error = %#v", err)
			}
			if test.status == http.StatusTooManyRequests && api.RetryAfter.Seconds() != 7 {
				t.Fatalf("Retry-After = %s", api.RetryAfter)
			}
		})
	}
}

func TestWidgetTailKeepsPageSizeAndRejectsDuplicateKeys(t *testing.T) {
	if _, ok := parseWidgetRow(json.RawMessage(`{"client_uuid":"id","is_active_in_account":true,"is_active_in_account":false}`)); ok {
		t.Fatal("ambiguous activity accepted")
	}
	full := widgetRowsJSON(250, func(i int) string { return fmt.Sprintf(`{"client_uuid":"other-%d","version":2}`, i) })
	client := widgetCheckClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("limit") != "250" {
			t.Errorf("page size changed")
		}
		if r.URL.Query().Get("page") == "1" {
			_, _ = fmt.Fprint(w, `{"_page":1,"_embedded":{"widgets":`+full+`}}`)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	got, err := client.CheckWidget(t.Context(), "fixture.amocrm.test", "fixture-token", "11111111-1111-4111-8111-111111111111")
	if err != nil || got.Reason != "widget_row_absent" {
		t.Fatalf("unexpected tail result: %+v %v", got, err)
	}
}
