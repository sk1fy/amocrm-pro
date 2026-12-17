package amocrm

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"
)

type ErrorKind string

const (
	ErrorUnauthorized ErrorKind = "unauthorized"
	ErrorPayment      ErrorKind = "payment_required"
	ErrorForbidden    ErrorKind = "forbidden"
	ErrorNotFound     ErrorKind = "not_found"
	ErrorValidation   ErrorKind = "validation"
	ErrorRateLimited  ErrorKind = "rate_limited"
	ErrorTemporary    ErrorKind = "temporary"
	ErrorPermanent    ErrorKind = "permanent"
	// ErrorOverloaded is local shedding: our own outgoing budget queue was
	// full, so no request reached amoCRM. Callers retry it like a 429.
	ErrorOverloaded ErrorKind = "overloaded"
)

// ErrOverloaded matches every locally shed call, whichever budget was full.
var ErrOverloaded = errors.New("amoCRM outgoing budget queue is full")

const (
	OAuthCategoryInvalidGrant          = "invalid_grant"
	OAuthCategoryInvalidClient         = "invalid_client"
	OAuthCategoryInvalidRequest        = "invalid_request"
	OAuthCategoryAmbiguousUnauthorized = "ambiguous_unauthorized"
	OAuthCategoryAmbiguousResponse     = "ambiguous_response"
	OAuthCategoryUnauthorized          = "unauthorized"
	OAuthCategoryForbidden             = "forbidden"
	OAuthCategoryRateLimited           = "rate_limited"
	OAuthCategoryTemporary             = "temporary"
	OAuthCategoryNetwork               = "network"
	OAuthCategoryDeadline              = "deadline"
	OAuthCategoryCanceled              = "canceled"
)

type APIError struct {
	Kind                ErrorKind
	StatusCode          int
	Retryable           bool
	RetryAfter          time.Duration
	InvalidRefreshToken bool
	Operation           string
	Category            string
}

// RetryDelay exposes provider Retry-After to the job runtime without leaking
// response bodies or credentials.
func (e *APIError) RetryDelay() time.Duration {
	if e.Kind == ErrorRateLimited || e.Kind == ErrorTemporary || e.Kind == ErrorOverloaded {
		return e.RetryAfter
	}
	return 0
}

// OAuthTransportError is a safe, bounded transport diagnostic for OAuth calls.
type OAuthTransportError struct {
	Operation string
	Err       error
}

func (e *OAuthTransportError) Error() string {
	return "amoCRM OAuth " + e.Operation + " transport error"
}
func (e *OAuthTransportError) Unwrap() error { return e.Err }
func (e *OAuthTransportError) Is(target error) bool {
	return target == ErrTransport
}

func (e *APIError) Error() string {
	if e.Kind == ErrorOverloaded {
		return ErrOverloaded.Error()
	}
	return fmt.Sprintf("amoCRM API returned HTTP %d (%s)", e.StatusCode, e.Kind)
}

func (e *APIError) Is(target error) bool {
	return target == ErrOverloaded && e.Kind == ErrorOverloaded
}

func classifyResponse(status int, header http.Header, now time.Time) *APIError {
	errorResponse := &APIError{StatusCode: status, Kind: ErrorPermanent}
	switch {
	case status == http.StatusUnauthorized:
		errorResponse.Kind = ErrorUnauthorized
	case status == http.StatusPaymentRequired:
		errorResponse.Kind = ErrorPayment
	case status == http.StatusForbidden:
		errorResponse.Kind = ErrorForbidden
	case status == http.StatusNotFound:
		errorResponse.Kind = ErrorNotFound
	case status == http.StatusBadRequest || status == http.StatusUnprocessableEntity:
		errorResponse.Kind = ErrorValidation
	case status == http.StatusTooManyRequests:
		errorResponse.Kind = ErrorRateLimited
		errorResponse.Retryable = true
		errorResponse.RetryAfter = retryAfter(header.Get("Retry-After"), now)
	case status == http.StatusRequestTimeout || status == http.StatusConflict || status >= 500:
		errorResponse.Kind = ErrorTemporary
		errorResponse.Retryable = true
	}
	return errorResponse
}

func retryAfter(raw string, now time.Time) time.Duration {
	if seconds, err := strconv.Atoi(raw); err == nil && seconds > 0 {
		return time.Duration(seconds) * time.Second
	}
	if parsed, err := http.ParseTime(raw); err == nil && parsed.After(now) {
		return parsed.Sub(now)
	}
	return 5 * time.Second
}
