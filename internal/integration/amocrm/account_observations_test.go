package amocrm

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func TestObservedCRMUsersRequireACompleteRoster(t *testing.T) {
	const userOne = `{"id":9007199254740993,"name":"First","email":"excluded@example.test","rights":{"is_active":true,"is_admin":false}}`
	const userTwo = `{"id":42,"name":"Second","rights":{"is_active":false,"is_admin":true}}`
	const next = `,"_links":{"next":{"href":"https://ignored.example.test/not-an-amo-endpoint"}}`
	page := func(users string, info string) string {
		return `{"_embedded":{"users":[` + users + `]}` + info + `}`
	}
	first := page(userOne, `,"_page":1,"_page_count":2,"_total_items":2`+next)
	second := page(userTwo, `,"_page":2,"_page_count":2,"_total_items":2`)
	tests := []struct {
		name      string
		responses []string
		want      int
	}{
		{"complete", []string{first, second}, 2},
		{"explicit empty", []string{page("", `,"_page":1,"_page_count":0,"_total_items":0`)}, 0},
		{"no content", []string{""}, -1},
		{"missing users", []string{`{"_embedded":{}}`}, -1},
		{"missing admin flag", []string{page(`{"id":1,"name":"Missing","rights":{"is_active":true}}`, "")}, -1},
		{"missing name", []string{page(`{"id":1,"rights":{"is_active":false,"is_admin":false}}`, "")}, -1},
		{"contradictory totals", []string{first, page(userTwo, `,"_page":2,"_page_count":2,"_total_items":3`)}, -1},
		{"missing next page", []string{page(userOne, `,"_page_count":2,"_total_items":2`)}, -1},
		{"duplicates across pages", []string{first, page(userOne, `,"_page":2,"_page_count":2,"_total_items":2`)}, -1},
		{"advertises oversized roster", []string{page(userOne, `,"_page_count":5`+next)}, -1},
		{"partial no content", []string{first, ""}, -1},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			client := observationTestClient(t, func(w http.ResponseWriter, r *http.Request) {
				page, err := strconv.Atoi(r.URL.Query().Get("page"))
				if err != nil || page < 1 || page > len(tc.responses) || r.URL.Path != "/api/v4/users" || r.URL.Query().Get("limit") != "250" || r.URL.Query().Get("with") != "phone_number" {
					t.Errorf("unexpected request %s", r.URL.RequestURI())
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				if tc.responses[page-1] == "" {
					w.WriteHeader(http.StatusNoContent)
					return
				}
				_, _ = fmt.Fprint(w, tc.responses[page-1])
			})
			users, err := client.ObserveCRMUsers(t.Context(), uuid.New())
			if tc.want < 0 {
				if !errors.Is(err, ErrIncompleteResponse) || users != nil {
					t.Fatalf("incomplete lookup returned users=%+v error=%v", users, err)
				}
				return
			}
			if err != nil || users == nil || len(users) != tc.want {
				t.Fatalf("expected a complete roster of %d, got users=%+v error=%v", tc.want, users, err)
			}
			if tc.want == 2 && (users[0].ID != 9007199254740993 || users[0].Name != "First" || !users[0].IsActive || users[0].IsAdmin ||
				users[1].ID != 42 || users[1].IsActive || !users[1].IsAdmin) {
				t.Fatalf("provider identity or rights changed in observation: %+v", users)
			}
		})
	}
}

func TestObservedAccountIdentityChecksIDAndProviderFields(t *testing.T) {
	client := observationTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v4/account" || r.URL.Query().Get("with") != "datetime_settings" {
			t.Errorf("unexpected account request: %s", r.URL.RequestURI())
		}
		_, _ = fmt.Fprint(w, `{"id":42,"name":"Acme","subdomain":"new-subdomain","_embedded":{"datetime_settings":{"timezone":"Europe/Moscow"}}}`)
	})
	id := uuid.New()
	identity, err := client.ObserveAccountIdentity(t.Context(), id, 42, "https://old-subdomain.amocrm.ru/")
	if err != nil || identity.CurrentDomain != "new-subdomain.amocrm.ru" || identity.DisplayName != "Acme" ||
		identity.TimeZone == nil || *identity.TimeZone != "Europe/Moscow" {
		t.Fatalf("unexpected confirmed identity %+v, %v", identity, err)
	}
	identity, err = client.ObserveAccountIdentity(t.Context(), id, 43, "old-subdomain.amocrm.ru")
	if !errors.Is(err, ErrIncompleteResponse) || identity.CurrentDomain != "" {
		t.Fatalf("mismatched upstream account returned identity %+v, %v", identity, err)
	}
}

func TestObservedAccountIdentityPaymentEvidenceComesFromIdentityEndpoint(t *testing.T) {
	client := observationTestClient(t, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusPaymentRequired) })
	installation := uuid.New()
	_, err := client.ObserveAccountIdentity(t.Context(), installation, 42, "fixture.amocrm.ru")
	if !errors.Is(err, ErrAccountIdentityPaymentRequired) {
		t.Fatalf("HTTP 402 on the account endpoint returned %v", err)
	}
	_, err = client.ObserveCRMUsers(t.Context(), installation)
	var provider *APIError
	if !errors.As(err, &provider) || provider.Kind != ErrorPayment || errors.Is(err, ErrAccountIdentityPaymentRequired) {
		t.Fatalf("HTTP 402 on the users endpoint returned %v", err)
	}
	unauthorized := observationTestClient(t, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusUnauthorized) })
	_, err = unauthorized.ObserveAccountIdentity(t.Context(), installation, 42, "fixture.amocrm.ru")
	if !errors.As(err, &provider) || provider.Kind != ErrorUnauthorized {
		t.Fatalf("HTTP 401 on the account endpoint returned %v", err)
	}
}

func observationTestClient(t *testing.T, handler http.HandlerFunc) *Client {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	client := NewClient(server.Client(), &fakeTokenProvider{baseURL: server.URL})
	client.resolveAccount = url.Parse
	return client
}

func TestInstalledWidgetVersionsMatchActiveOAuthClientsAcrossPages(t *testing.T) {
	installation := uuid.New()
	wanted, disabled := uuid.NewString(), uuid.NewString()
	calls := 0
	client := observationTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.URL.Path != "/api/v4/widgets" || r.URL.Query().Get("page") != strconv.Itoa(calls) {
			t.Errorf("unexpected request %s", r.URL.RequestURI())
		}
		if calls == 1 {
			_, _ = fmt.Fprintf(w, `{"_links":{"next":{"href":"https://ignored.example.test"}},"_embedded":{"widgets":[{"client_uuid":%q,"version":"9","is_active_in_account":false},{"client_uuid":null,"version":"1","is_active_in_account":true}]}}`, disabled)
			return
		}
		_, _ = fmt.Fprintf(w, `{"_embedded":{"widgets":[{"client_uuid":%q,"version":"1.12.4","is_active_in_account":true}]}}`, wanted)
	})
	got, err := client.InstalledWidgetVersions(t.Context(), installation, map[string]string{wanted: "first", disabled: "second"})
	if err != nil || calls != 2 || len(got) != 1 || got["first"] != "1.12.4" {
		t.Fatalf("calls=%d, versions=%v, err=%v", calls, got, err)
	}
}

func TestInstalledWidgetVersionsHandlesNumericVersionsAndNullableFieldsAcrossPages(t *testing.T) {
	installation := uuid.New()
	wanted := uuid.NewString()
	large := "123456789012345678901234567890"
	firstRows := make([]string, 0, 250)
	for i := 0; i < 250; i++ {
		if i == 0 {
			firstRows = append(firstRows, `{"client_uuid":null,"version":null,"is_active_in_account":null}`)
		} else {
			firstRows = append(firstRows, fmt.Sprintf(`{"client_uuid":"other-%d","version":%d,"is_active_in_account":false}`, i, i))
		}
	}
	secondRows := make([]string, 0, 248)
	for i := 0; i < 248; i++ {
		if i == 0 {
			secondRows = append(secondRows, fmt.Sprintf(`{"client_uuid":%q,"version":%s,"is_active_in_account":true}`, wanted, large))
		} else {
			secondRows = append(secondRows, fmt.Sprintf(`{"client_uuid":"tail-%d","version":null,"is_active_in_account":null}`, i))
		}
	}
	calls := 0
	client := observationTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.URL.Path != "/api/v4/widgets" || r.URL.Query().Get("limit") != "250" {
			t.Errorf("unexpected request %s", r.URL.RequestURI())
		}
		if r.URL.Query().Get("page") == "1" {
			_, _ = fmt.Fprintf(w, `{"_page":1,"_links":{"next":{"href":"https://ignored.example.test"}},"_embedded":{"widgets":[%s]}}`, strings.Join(firstRows, ","))
			return
		}
		_, _ = fmt.Fprintf(w, `{"_page":2,"_links":{"prev":{"href":"https://ignored.example.test"}},"_embedded":{"widgets":[%s]}}`, strings.Join(secondRows, ","))
	})
	got, err := client.InstalledWidgetVersions(t.Context(), installation, map[string]string{wanted: "first"})
	if err != nil || calls != 2 || len(got) != 1 || got["first"] != large {
		t.Fatalf("calls=%d versions=%v err=%v", calls, got, err)
	}
}

func TestInstalledWidgetVersionsRequiresCompleteConsistentDirectory(t *testing.T) {
	wanted := uuid.NewString()
	for name, second := range map[string]string{
		"missing widgets":     `{}`,
		"conflicting status":  fmt.Sprintf(`{"_embedded":{"widgets":[{"client_uuid":%q,"is_active_in_account":false}]}}`, wanted),
		"conflicting version": fmt.Sprintf(`{"_embedded":{"widgets":[{"client_uuid":%q,"is_active_in_account":true,"version":3}]}}`, wanted),
	} {
		t.Run(name, func(t *testing.T) {
			client := observationTestClient(t, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Query().Get("page") == "1" {
					_, _ = fmt.Fprintf(w, `{"_links":{"next":{"href":"https://ignored.example.test"}},"_embedded":{"widgets":[{"client_uuid":%q,"is_active_in_account":true,"version":2}]}}`, wanted)
					return
				}
				_, _ = fmt.Fprint(w, second)
			})
			got, err := client.InstalledWidgetVersions(t.Context(), uuid.New(), map[string]string{wanted: "first"})
			if !errors.Is(err, ErrIncompleteResponse) || len(got) != 0 {
				t.Fatalf("unverified widget version: %+v, err=%v", got, err)
			}
		})
	}
}

func TestAccountRosterOnlySuppliesActiveAdministratorContacts(t *testing.T) {
	client := observationTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("with") != "phone_number" {
			t.Error("missing phone_number request")
		}
		_, _ = fmt.Fprint(w, `{"_embedded":{"users":[
 {"id":1,"name":"Visible","email":"admin@example.invalid","phone_number":"+7 (000) 000-00-00","rights":{"is_active":true,"is_admin":true}},
 {"id":2,"name":"Inactive","email":"inactive@example.invalid","phone_number":"+70000000001","rights":{"is_active":false,"is_admin":true}},
 {"id":3,"name":"Ordinary","email":"ordinary@example.invalid","phone_number":"+70000000002","rights":{"is_active":true,"is_admin":false}},
 {"id":4,"name":"Malformed","email":"bad","phone_number":{"value":"unknown"},"rights":{"is_active":true,"is_admin":true}}
 ]}}`)
	})
	users, err := client.ObserveCRMUsers(t.Context(), uuid.New())
	if err != nil || len(users) != 4 || users[0].AdminEmail != "admin@example.invalid" || users[0].AdminPhone != "+70000000000" {
		t.Fatal("missing active administrator contacts", err)
	}
	for _, u := range users[1:] {
		if u.AdminPhone != "" || u.AdminEmail != "" {
			t.Fatalf("unexpected contact data for user %d", u.ID)
		}
	}
}
