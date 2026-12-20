package widgetauth

import (
	"errors"
	"net/http"
	"strings"

	"github.com/sk1fy/amocrm-pro/internal/transport/httpmiddleware"
)

// Middleware creates net/http middleware backed by authenticator.
func Middleware(authenticator *Authenticator) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return authenticator.Middleware(next)
	}
}

// VerificationMiddleware validates a token but defers durable jti consumption
// to the downstream action transaction.
func VerificationMiddleware(authenticator *Authenticator) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return authenticator.VerificationMiddleware(next)
	}
}

// Middleware authenticates a strict X-Auth-Token or compatibility
// Authorization: Bearer token and adds its Principal to the request context.
func (a *Authenticator) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		rawToken, headerReason, ok := requestToken(request.Header)
		if !ok {
			httpmiddleware.WidgetReason(response, headerReason)
			a.logHeaderRejection(request, headerReason)
			unauthorized(response)
			return
		}

		principal, err := a.Authenticate(request.Context(), rawToken)
		if err != nil {
			httpmiddleware.WidgetReason(response, failureReason(err))
			a.logAuthRejection(request, err)
			if errors.Is(err, ErrInvalidToken) || errors.Is(err, ErrReplay) {
				unauthorized(response)
				return
			}
			http.Error(response, "internal server error", http.StatusInternalServerError)
			return
		}
		next.ServeHTTP(response, request.WithContext(ContextWithPrincipal(request.Context(), principal)))
	})
}

// VerificationMiddleware adds a cryptographically verified principal to the
// context without consuming its jti. It is only safe when the next handler
// consumes Principal.UsedToken atomically with its durable side effect.
func (a *Authenticator) VerificationMiddleware(next http.Handler) http.Handler {
	return a.VerifyWithAdmission(next, nil)
}

// VerifyWithAdmission never passes a denied identity to downstream handlers.
func (a *Authenticator) VerifyWithAdmission(next http.Handler, admit func(http.ResponseWriter, Principal) bool) http.Handler {
	return http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		rawToken, headerReason, ok := requestToken(request.Header)
		if !ok {
			httpmiddleware.WidgetReason(response, headerReason)
			a.logHeaderRejection(request, headerReason)
			unauthorized(response)
			return
		}

		principal, err := a.Verify(request.Context(), rawToken)
		if err != nil {
			var denial *statusDenial
			if errors.As(err, &denial) {
				a.rejectStatus(response, request, denial, admit)
				return
			}
			httpmiddleware.WidgetReason(response, failureReason(err))
			a.logAuthRejection(request, err)
			if errors.Is(err, ErrInvalidToken) {
				unauthorized(response)
				return
			}
			http.Error(response, "internal server error", http.StatusInternalServerError)
			return
		}
		next.ServeHTTP(response, request.WithContext(ContextWithPrincipal(request.Context(), principal)))
	})
}

func (a *Authenticator) logHeaderRejection(request *http.Request, reason string) {
	if a == nil || a.logger == nil {
		return
	}
	a.logger.Warn("widget auth rejected",
		"request_id", httpmiddleware.RequestIDFromContext(request.Context()).String(),
		"reason_code", reason,
	)
}

func (a *Authenticator) logAuthRejection(request *http.Request, err error) {
	if a == nil || a.logger == nil {
		return
	}
	attrs := []any{
		"request_id", httpmiddleware.RequestIDFromContext(request.Context()).String(),
		"reason_code", failureReason(err),
	}
	var failure *Failure
	if errors.As(err, &failure) {
		attrs = append(attrs, failure.logAttrs()...)
	}
	a.logger.Warn("widget auth rejected", attrs...)
}

func requestToken(header http.Header) (string, string, bool) {
	widgetTokens := header.Values("X-Auth-Token")
	authorization := header.Values("Authorization")
	if len(widgetTokens) > 0 && len(authorization) > 0 {
		return "", reasonHeadersConflict, false
	}
	if len(widgetTokens) > 0 {
		if len(widgetTokens) != 1 || widgetTokens[0] == "" {
			return "", reasonXAuthTokenInvalid, false
		}
		return widgetTokens[0], "", true
	}
	if len(authorization) == 0 {
		return "", reasonHeaderMissing, false
	}
	if len(authorization) != 1 {
		return "", reasonAuthorizationInvalid, false
	}
	token, ok := bearerToken(authorization[0])
	if !ok {
		return "", reasonAuthorizationInvalid, false
	}
	return token, "", true
}

func bearerToken(header string) (string, bool) {
	parts := strings.Fields(header)
	if len(parts) != 2 || !strings.EqualFold(parts[0], "Bearer") || parts[1] == "" {
		return "", false
	}
	return parts[1], true
}

func unauthorized(response http.ResponseWriter) {
	response.Header().Set("WWW-Authenticate", "Bearer")
	http.Error(response, "unauthorized", http.StatusUnauthorized)
}
