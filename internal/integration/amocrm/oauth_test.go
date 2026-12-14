package amocrm

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
)

func TestOAuthRefreshReportsExplicitInvalidGrant(t *testing.T) {
	for _, tt := range []struct {
		name   string
		status int
		body   string
		want   bool
	}{
		{"invalid grant", http.StatusBadRequest, `{"error":"invalid_grant"}`, true},
		{"unauthorized grant", 401, `{"error":"invalid_grant"}`, true},
		{"wrong client", 401, `{"error":"invalid_client"}`, false},
		{"ambiguous", 401, `{"error":"invalid_grant"}{}`, false},
		{"provider failure", 503, `{"error":"invalid_grant"}`, false},
		{"invalid request", http.StatusBadRequest, `{"error":"invalid_request"}`, false},
		{"unstructured failure", http.StatusBadRequest, "upstream error", false},
		{"possibly consumed refresh token", http.StatusUnauthorized,
			`{"hint":"Token has been revoked","type":"https://developers.amocrm.ru/v3/errors/OAuthProblemJson","status":401}`, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tt.status)
				_, _ = io.WriteString(w, tt.body)
			}))
			defer server.Close()
			client := NewOAuthClient(server.Client())
			client.resolveAccount = func(string) (*url.URL, error) { return url.Parse(server.URL) }
			_, err := client.Refresh(t.Context(), "fixture.amocrm.test", OAuthCredentials{}, "fixture")
			var api *APIError
			if !errors.As(err, &api) || api.StatusCode != tt.status || api.InvalidRefreshToken != tt.want {
				t.Fatalf("refresh error: %#v", err)
			}
		})
	}
}
