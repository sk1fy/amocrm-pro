package oauth

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/sk1fy/amocrm-pro/internal/integration/amocrm"
)

// OAuthFailure is a bounded diagnostic for account and refresh calls. It never
// includes tokens, client secrets, response bodies or provider URLs.
type OAuthFailure struct {
	Operation    string
	Category     string
	StatusCode   int
	TokenVersion int64
	RetryAfter   time.Duration
	cause        error
}

func (e *OAuthFailure) Error() string {
	if e.StatusCode > 0 {
		return fmt.Sprintf("OAuth %s failed: %s (HTTP %d, token version %d)",
			e.Operation, e.Category, e.StatusCode, e.TokenVersion)
	}
	return fmt.Sprintf("OAuth %s failed: %s (token version %d)",
		e.Operation, e.Category, e.TokenVersion)
}

func (e *OAuthFailure) Unwrap() error { return e.cause }

// RetryDelay lets the job runtime honor provider Retry-After without parsing
// unsafe error strings.
func (e *OAuthFailure) RetryDelay() time.Duration {
	if e.RetryAfter > 0 {
		return e.RetryAfter
	}
	return 0
}

func (e *OAuthFailure) DefinitiveGrantRejection() bool {
	return e.Category == amocrm.OAuthCategoryInvalidGrant
}

func (e *OAuthFailure) DefinitiveClientRejection() bool {
	return e.Category == amocrm.OAuthCategoryInvalidClient
}

func newOAuthFailure(operation string, version int64, err error) *OAuthFailure {
	failure := &OAuthFailure{Operation: operation, TokenVersion: version, cause: err}
	var apiErr *amocrm.APIError
	var transport *amocrm.OAuthTransportError
	switch {
	case errors.As(err, &apiErr):
		failure.StatusCode = apiErr.StatusCode
		failure.Category = apiErr.Category
		failure.RetryAfter = apiErr.RetryAfter
		if failure.Category == "" {
			if apiErr.InvalidRefreshToken {
				failure.Category = amocrm.OAuthCategoryInvalidGrant
			} else {
				switch apiErr.Kind {
				case amocrm.ErrorUnauthorized:
					failure.Category = amocrm.OAuthCategoryAmbiguousUnauthorized
				case amocrm.ErrorValidation:
					failure.Category = amocrm.OAuthCategoryAmbiguousResponse
				case amocrm.ErrorRateLimited:
					failure.Category = amocrm.OAuthCategoryRateLimited
				case amocrm.ErrorTemporary:
					failure.Category = amocrm.OAuthCategoryTemporary
				default:
					failure.Category = string(apiErr.Kind)
				}
			}
		}
	case errors.Is(err, context.DeadlineExceeded):
		failure.Category = amocrm.OAuthCategoryDeadline
	case errors.Is(err, context.Canceled):
		failure.Category = amocrm.OAuthCategoryCanceled
	case errors.As(err, &transport) || errors.Is(err, amocrm.ErrTransport):
		failure.Category = amocrm.OAuthCategoryNetwork
	default:
		failure.Category = amocrm.OAuthCategoryAmbiguousResponse
	}
	switch failure.Category {
	case amocrm.OAuthCategoryInvalidGrant, amocrm.OAuthCategoryInvalidClient, amocrm.OAuthCategoryInvalidRequest,
		amocrm.OAuthCategoryAmbiguousUnauthorized, amocrm.OAuthCategoryAmbiguousResponse, amocrm.OAuthCategoryUnauthorized,
		amocrm.OAuthCategoryForbidden, amocrm.OAuthCategoryRateLimited, amocrm.OAuthCategoryTemporary, amocrm.OAuthCategoryNetwork,
		amocrm.OAuthCategoryDeadline, amocrm.OAuthCategoryCanceled:
	default:
		failure.Category = amocrm.OAuthCategoryAmbiguousResponse
	}
	return failure
}

func (e *OAuthFailure) RetryableError() bool {
	switch e.Category {
	case amocrm.OAuthCategoryRateLimited, amocrm.OAuthCategoryTemporary,
		amocrm.OAuthCategoryNetwork, amocrm.OAuthCategoryDeadline:
		return true
	}
	return false
}
