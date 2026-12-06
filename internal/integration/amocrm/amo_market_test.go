package amocrm

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"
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

func TestObserveMarketInstallationsUsesStorefrontAndExcludesPrivate(t *testing.T) {
	client := observationTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != ownMarketPath || r.Header.Get("X-Requested-With") != "XMLHttpRequest" {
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
	codes := []string{"storefront", "private", "removed", "v4-only"}
	result, err := client.ObserveMarketInstallations(t.Context(), uuid.New(), codes)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Active) != 1 || !result.Active["storefront"] || !slices.Equal(result.Excluded, []string{"private"}) {
		t.Fatalf("unexpected storefront result: %+v", result)
	}
}

func TestObserveMarketInstallationsPagination(t *testing.T) {
	for _, tc := range []struct {
		name     string
		count    int
		repeated bool
	}{{"reported total", 20, false}, {"no reported total", 0, false}, {"repeated response", 20, true}} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			client := observationTestClient(t, func(w http.ResponseWriter, r *http.Request) {
				calls++
				offset := r.URL.Query().Get("offset")
				rows := make([]map[string]any, 0, 19)
				if offset == "0" || tc.repeated {
					for i := 0; i < 19; i++ {
						rows = append(rows, map[string]any{"code": fmt.Sprintf("private-%d", i), "type": "widget", "is_private": true})
					}
				} else if offset == "19" {
					rows = append(rows, map[string]any{"code": "found", "type": "widget", "is_private": false, "status": "installed", "active": true})
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"count": tc.count, "integrations": rows})
			})
			result, err := client.ObserveMarketInstallations(t.Context(), uuid.New(), []string{"found"})
			if calls != 2 || tc.repeated && (err == nil || result.Active != nil) || !tc.repeated && (err != nil || !result.Active["found"]) {
				t.Fatalf("calls=%d, result=%+v, error=%v", calls, result, err)
			}
		})
	}
}

func TestObserveMarketInstallationsConfirmsUnpaginatedResponse(t *testing.T) {
	for _, unpaginated := range []bool{true, false} {
		t.Run(strconv.FormatBool(unpaginated), func(t *testing.T) {
			var queries []string
			client := observationTestClient(t, func(w http.ResponseWriter, r *http.Request) {
				queries = append(queries, r.URL.RawQuery)
				rows := []map[string]any{{"code": "public", "type": "widget", "is_private": false, "active": true, "status": "installed"}}
				for len(rows) < 19 {
					rows = append(rows, map[string]any{"code": fmt.Sprintf("private-%d", len(rows)), "is_private": true})
				}
				if !unpaginated && r.URL.Query().Get("limit") == "1" {
					rows = rows[:1]
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"count": 0, "integrations": rows})
			})
			observed, err := client.ObserveMarketInstallations(t.Context(), uuid.New(), []string{"public"})
			if unpaginated && (err != nil || !observed.Active["public"]) ||
				!unpaginated && (err == nil || observed.Active != nil) {
				t.Fatalf("result %+v, error %v", observed, err)
			}
			want := []string{"limit=19&offset=0", "limit=19&offset=19", "limit=1&offset=0"}
			if !slices.Equal(queries, want) {
				t.Fatalf("queries = %v, want %v", queries, want)
			}
		})
	}
}

type marketRecoveryTokens struct {
	*fakeTokenProvider
	recovered *AccessToken
}

func (p *marketRecoveryTokens) Token(ctx context.Context, id uuid.UUID) (AccessToken, error) {
	if p.recovered != nil {
		return *p.recovered, nil
	}
	return p.fakeTokenProvider.Token(ctx, id)
}

func (p *marketRecoveryTokens) RefreshIfCurrent(ctx context.Context, observed AccessToken) (AccessToken, error) {
	token, err := p.fakeTokenProvider.RefreshIfCurrent(ctx, observed)
	if err == nil {
		p.recovered = &token
	}
	return token, err
}

func TestObserveMarketInstallationsRecoversOnlyConfirmedOAuthFailure(t *testing.T) {
	for _, officialRejects := range []bool{true, false} {
		t.Run(strconv.FormatBool(officialRejects), func(t *testing.T) {
			var storefrontCalls int
			client := observationTestClient(t, func(w http.ResponseWriter, r *http.Request) {
				old := r.Header.Get("Authorization") == "Bearer old"
				switch r.URL.Path {
				case "/api/v4/account":
					if old && officialRejects {
						w.WriteHeader(http.StatusUnauthorized)
						return
					}
					fmt.Fprint(w, `{"id":42}`)
				case ownMarketPath:
					storefrontCalls++
					if old {
						w.WriteHeader(http.StatusUnauthorized)
						return
					}
					fmt.Fprint(w, `{"count":0,"integrations":[{"code":"public","type":"widget","is_private":false,"active":true,"status":"installed"}]}`)
				default:
					t.Errorf("unexpected request %s", r.URL.Path)
					w.WriteHeader(http.StatusNotFound)
				}
			})
			provider := &marketRecoveryTokens{fakeTokenProvider: client.tokens.(*fakeTokenProvider)}
			client.tokens = provider
			observed, err := client.ObserveMarketInstallations(t.Context(), uuid.New(), []string{"public"})
			if officialRejects {
				if err != nil || !observed.Active["public"] || provider.recovered == nil || storefrontCalls != 2 {
					t.Fatalf("recovery result %+v, error %v, storefront calls %d", observed, err, storefrontCalls)
				}
			} else if err == nil || provider.recovered != nil || storefrontCalls != 1 || provider.markedReauth != 0 {
				t.Fatalf("storefront-only refusal changed authorization, error %v, storefront calls %d", err, storefrontCalls)
			}
		})
	}
}
