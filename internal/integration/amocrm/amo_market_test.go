package amocrm

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/sk1fy/amocrm-pro/internal/serviceapi"
)

func TestObserveAmoMarketConfirmsOnlyExplicitPublicFactsFromCompletePages(t *testing.T) {
	const next = `,"_links":{"next":{"href":"https://ignored.example.test/api/v4/widgets?page=2"}}`
	full := []string{
		`{"code":"public-one","is_active_in_account":true}`,
		`{"code":"public-two","is_active_in_account":false}`,
	}
	for len(full) < 250 {
		full = append(full, fmt.Sprintf(`{"code":"private-%d"}`, len(full)))
	}
	fullPage := `{"_page":1,"_links":{},"_embedded":{"widgets":[` + strings.Join(full, ",") + `]}}`
	const empty = `{"_page":2,"_links":{},"_embedded":{"widgets":[]}}`
	const noContent = "204"
	tests := []struct {
		name  string
		pages []string
		ok    bool
	}{
		{
			name: "explicit public true and false",
			pages: []string{
				`{"_page":1,"_page_count":2,"_total_items":3,"_embedded":{"widgets":[{"code":"public-one","is_active_in_account":true},{"code":"private","is_active_in_account":true}]}` + next + `}`,
				`{"_page":2,"_page_count":2,"_total_items":3,"_links":{},"_embedded":{"widgets":[{"code":"public-two","is_active_in_account":false}]}}`,
			},
			ok: true,
		},
		{"full page exact HAL tail", []string{fullPage, empty}, true},
		{"full page exact HTTP 204 tail", []string{fullPage, noContent}, true},
		{"full page ambiguous 200 tail", []string{fullPage, "{}"}, false},
		{"full page 404 tail", []string{fullPage, ""}, false},
		{"advertised next page empty HAL", []string{
			`{"_embedded":{"widgets":[{"code":"public-two","is_active_in_account":false}]}` + next + `}`, empty,
		}, false},
		{"advertised next page 204", []string{
			`{"_embedded":{"widgets":[{"code":"public-two","is_active_in_account":false}]}` + next + `}`, noContent,
		}, false},
		{"missing flag", []string{`{"_links":{},"_embedded":{"widgets":[{"code":"public-two"}]}}`}, false},
		{"null flag", []string{`{"_links":{},"_embedded":{"widgets":[{"code":"public-two","is_active_in_account":null}]}}`}, false},
		{"missing page", []string{`{"_page_count":2,"_links":{},"_embedded":{"widgets":[{"code":"public-two","is_active_in_account":false}]}}`}, false},
		{"second page not found", []string{`{"_embedded":{"widgets":[{"code":"public-two","is_active_in_account":false}]}` + next + `}`, ""}, false},
		{"second page contradictory total", []string{
			`{"_total_items":2,"_embedded":{"widgets":[{"code":"public-two","is_active_in_account":false}]}` + next + `}`,
			`{"_total_items":3,"_embedded":{"widgets":[{"code":"public-one","is_active_in_account":true}]}}`,
		}, false},
		{"repeated code", []string{
			`{"_embedded":{"widgets":[{"code":"public-two","is_active_in_account":false}]}` + next + `}`,
			`{"_links":{},"_embedded":{"widgets":[{"code":"public-two","is_active_in_account":true}]}}`,
		}, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			client := observationTestClient(t, func(w http.ResponseWriter, r *http.Request) {
				page, err := strconv.Atoi(r.URL.Query().Get("page"))
				if err != nil || page < 1 || page > len(tc.pages) || r.URL.Path != "/api/v4/widgets" {
					t.Errorf("unexpected request %s", r.URL.RequestURI())
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				switch tc.pages[page-1] {
				case "":
					w.WriteHeader(http.StatusNotFound)
					return
				case noContent:
					w.WriteHeader(http.StatusNoContent)
					return
				}
				_, _ = fmt.Fprint(w, tc.pages[page-1])
			})
			data, err := client.ObserveAmoMarket(t.Context(), uuid.New(), []string{"public-one", "public-two", "absent"})
			if !tc.ok {
				if err == nil || data != nil {
					t.Fatalf("partial provider data became facts: %v, %v", data, err)
				}
				return
			}
			if second, present := data["public-two"]; err != nil || len(data) != 2 || !data["public-one"] || !present || second {
				t.Fatalf("unexpected public facts %v, %v", data, err)
			}
		})
	}
}

func TestReconcileMarketInstallationsUsesStorefrontAndExcludesPrivate(t *testing.T) {
	client := observationTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.RequestURI() != ownMarketPath || r.Header.Get("X-Requested-With") != "XMLHttpRequest" {
			t.Errorf("unexpected request %s", r.URL.RequestURI())
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		fmt.Fprint(w, `{"count":0,"integrations":{
			"one":{"code":"storefront","type":"widget","is_private":false,"active":true,"status":"installed"},
			"two":{"code":"private","type":"widget","is_private":true,"active":true,"status":"installed"},
			"three":{"code":"absent-from-catalog","type":"widget","is_private":false,"active":true,"status":"installed"},
			"four":{"code":"removed","type":"widget","is_private":false,"active":false,"status":"install"}
		}}`)
	})
	states := serviceapi.ObservedAmoMarket{"private": true, "removed": true, "v4-only": true}
	codes := []string{"storefront", "private", "removed", "v4-only"}
	if err := client.ReconcileMarketInstallations(t.Context(), uuid.New(), codes, states); err != nil {
		t.Fatal(err)
	}
	removed, seen := states["removed"]
	if len(states) != 3 || !states["storefront"] || !states["v4-only"] || !seen || removed {
		t.Fatalf("unexpected reconciled installation states: %v", states)
	}
}
