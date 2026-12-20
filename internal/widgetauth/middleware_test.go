package widgetauth

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/golang-jwt/jwt/v5"
)

func TestMiddlewareAddsVerifiedPrincipalToContext(t *testing.T) {
	t.Parallel()

	fixture := newAuthFixture(t)
	rawToken := signClaims(t, fixture.claims, fixture.secret, jwt.SigningMethodHS256)
	called := false
	handler := fixture.authenticator.Middleware(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		called = true
		principal, ok := PrincipalFromContext(request.Context())
		if !ok || principal.TokenID != testTokenID || principal.AccountID != 12345678 {
			t.Fatalf("PrincipalFromContext() = %+v/%v", principal, ok)
		}
		response.WriteHeader(http.StatusNoContent)
	}))

	request := httptest.NewRequest(http.MethodGet, "/widget/bootstrap", nil)
	request.Header.Set("Authorization", "Bearer "+rawToken)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)

	if !called {
		t.Fatal("next handler was not called")
	}
	if response.Code != http.StatusNoContent {
		t.Fatalf("response status = %d, want %d", response.Code, http.StatusNoContent)
	}
	if fixture.repository.consumeCalls != 1 {
		t.Fatalf("consume calls = %d, want 1", fixture.repository.consumeCalls)
	}
}

func TestMiddlewareAcceptsXAuthToken(t *testing.T) {
	t.Parallel()

	fixture := newAuthFixture(t)
	rawToken := signClaims(t, fixture.claims, fixture.secret, jwt.SigningMethodHS256)
	handler := Middleware(fixture.authenticator)(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		if _, ok := PrincipalFromContext(request.Context()); !ok {
			t.Fatal("authenticated principal is missing")
		}
		response.WriteHeader(http.StatusNoContent)
	}))
	request := httptest.NewRequest(http.MethodGet, "/widget/bootstrap", nil)
	request.Header.Set("X-Auth-Token", rawToken)
	response := httptest.NewRecorder()

	handler.ServeHTTP(response, request)

	if response.Code != http.StatusNoContent {
		t.Fatalf("response status = %d, want %d", response.Code, http.StatusNoContent)
	}
	if fixture.repository.consumeCalls != 1 {
		t.Fatalf("consume calls = %d, want 1", fixture.repository.consumeCalls)
	}
}

func TestVerificationMiddlewareDefersTokenConsumption(t *testing.T) {
	t.Parallel()

	fixture := newAuthFixture(t)
	rawToken := signClaims(t, fixture.claims, fixture.secret, jwt.SigningMethodHS256)
	handler := VerificationMiddleware(fixture.authenticator)(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		if _, ok := PrincipalFromContext(request.Context()); !ok {
			t.Fatal("verified principal is missing")
		}
		response.WriteHeader(http.StatusNoContent)
	}))
	request := httptest.NewRequest(http.MethodPost, "/widget/actions/ping", nil)
	request.Header.Set("X-Auth-Token", rawToken)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusNoContent {
		t.Fatalf("response status = %d, want %d", response.Code, http.StatusNoContent)
	}
	if fixture.repository.consumeCalls != 0 {
		t.Fatalf("consume calls = %d, want 0", fixture.repository.consumeCalls)
	}
}

func TestMiddlewareRejectsAmbiguousOrRepeatedTokenHeaders(t *testing.T) {
	t.Parallel()

	tests := map[string]func(http.Header, string){
		"both token headers": func(header http.Header, rawToken string) {
			header.Set("X-Auth-Token", rawToken)
			header.Set("Authorization", "Bearer "+rawToken)
		},
		"repeated X-Auth-Token": func(header http.Header, rawToken string) {
			header.Add("X-Auth-Token", rawToken)
			header.Add("X-Auth-Token", rawToken)
		},
		"repeated Authorization": func(header http.Header, rawToken string) {
			header.Add("Authorization", "Bearer "+rawToken)
			header.Add("Authorization", "Bearer "+rawToken)
		},
	}
	for name, setHeaders := range tests {
		name, setHeaders := name, setHeaders
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fixture := newAuthFixture(t)
			rawToken := signClaims(t, fixture.claims, fixture.secret, jwt.SigningMethodHS256)
			setHeaders := setHeaders
			for middlewareName, middleware := range map[string]func(http.Handler) http.Handler{
				"authenticate": fixture.authenticator.Middleware,
				"verify":       fixture.authenticator.VerificationMiddleware,
			} {
				t.Run(middlewareName, func(t *testing.T) {
					called := false
					handler := middleware(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
						called = true
					}))
					request := httptest.NewRequest(http.MethodGet, "/widget/bootstrap", nil)
					setHeaders(request.Header, rawToken)
					response := httptest.NewRecorder()

					handler.ServeHTTP(response, request)

					if called {
						t.Fatal("next handler was called")
					}
					if response.Code != http.StatusUnauthorized {
						t.Fatalf("response status = %d, want %d", response.Code, http.StatusUnauthorized)
					}
				})
			}
			if fixture.repository.consumeCalls != 0 {
				t.Fatalf("consume calls = %d, want 0", fixture.repository.consumeCalls)
			}
		})
	}
}

func TestMiddlewareRejectsMissingInvalidAndReplayedTokens(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		header       string
		configure    func(*authFixture)
		makeToken    bool
		wantConsumed int
	}{
		"missing":      {},
		"wrong scheme": {header: "Basic credentials"},
		"malformed":    {header: "Bearer not-a-jwt"},
		"replay": {
			makeToken: true,
			configure: func(fixture *authFixture) {
				fixture.repository.consumeError = ErrReplay
			},
			wantConsumed: 1,
		},
	}
	for name, test := range tests {
		name, test := name, test
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fixture := newAuthFixture(t)
			if test.configure != nil {
				test.configure(&fixture)
			}
			header := test.header
			if test.makeToken {
				header = "Bearer " + signClaims(t, fixture.claims, fixture.secret, jwt.SigningMethodHS256)
			}
			called := false
			handler := Middleware(fixture.authenticator)(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
				called = true
			}))
			request := httptest.NewRequest(http.MethodGet, "/widget/bootstrap", nil)
			request.Header.Set("Authorization", header)
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)

			if called {
				t.Fatal("next handler was called")
			}
			if response.Code != http.StatusUnauthorized {
				t.Fatalf("response status = %d, want %d", response.Code, http.StatusUnauthorized)
			}
			if got := response.Header().Get("WWW-Authenticate"); got != "Bearer" {
				t.Fatalf("WWW-Authenticate = %q, want Bearer", got)
			}
			if fixture.repository.consumeCalls != test.wantConsumed {
				t.Fatalf("consume calls = %d, want %d", fixture.repository.consumeCalls, test.wantConsumed)
			}
		})
	}
}

func TestMiddlewareReturnsInternalServerErrorForRepositoryFailure(t *testing.T) {
	t.Parallel()

	fixture := newAuthFixture(t)
	fixture.repository.findError = errors.New("database unavailable")
	rawToken := signClaims(t, fixture.claims, fixture.secret, jwt.SigningMethodHS256)
	handler := fixture.authenticator.Middleware(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Fatal("next handler was called")
	}))
	request := httptest.NewRequest(http.MethodGet, "/widget/bootstrap", nil)
	request.Header.Set("Authorization", "Bearer "+rawToken)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)

	if response.Code != http.StatusInternalServerError {
		t.Fatalf("response status = %d, want %d", response.Code, http.StatusInternalServerError)
	}
}

func TestPrincipalContextHelpers(t *testing.T) {
	t.Parallel()

	request := httptest.NewRequest(http.MethodGet, "/", nil)
	if _, ok := PrincipalFromContext(request.Context()); ok {
		t.Fatal("PrincipalFromContext() unexpectedly found a principal")
	}
	want := Principal{AccountID: 42, UserID: 99, TokenID: "token"}
	got, ok := PrincipalFromContext(ContextWithPrincipal(request.Context(), want))
	if !ok || got != want {
		t.Fatalf("PrincipalFromContext() = %+v/%v, want %+v/true", got, ok, want)
	}
}

func TestVerifiedStatusDenial(t *testing.T) {
	f := newAuthFixture(t)
	f.repository.material.status = "reauth_required"
	token := signClaims(t, f.claims, f.secret, jwt.SigningMethodHS256)
	h := f.authenticator.VerifyWithAdmission(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Fatal("inactive installation admitted") }), func(http.ResponseWriter, Principal) bool { return true })
	check := func(origin, raw string, want bool) {
		t.Helper()
		r := httptest.NewRequest(http.MethodGet, "/connection", nil)
		r.Header.Set("Origin", origin)
		r.Header.Set("X-Auth-Token", raw)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != 401 || (w.Body.String() == `{"error":{"code":"oauth_revoked"}}`) != want {
			t.Fatalf("unexpected response %d %s", w.Code, w.Body)
		}
	}
	check("", token, false)
	f.repository.material.revoked = true
	check("https://other.amocrm.ru", token, false)
	check("", token+"bad", false)
	check("", token, true)
	check("", token, false)
}
