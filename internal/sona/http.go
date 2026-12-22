package sona

import (
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
)

var (
	ErrInvalidRequest = errors.New("invalid_request")
	ErrInvalidEvent   = errors.New("invalid_event")
	ErrTooLarge       = errors.New("payload_too_large")
	ErrForbidden      = errors.New("forbidden")
	ErrConflict       = errors.New("event_conflict")
	ErrRateLimited    = errors.New("rate_limited")
	ErrUnavailable    = errors.New("unavailable")
)

type Event struct {
	EventID        uuid.UUID       `json:"event_id"`
	AttemptID      uuid.UUID       `json:"attempt_id"`
	Type           string          `json:"type"`
	AmoAccountID   string          `json:"amo_account_id"`
	AmoUserID      string          `json:"amo_user_id"`
	Domain         string          `json:"domain"`
	ObservedAt     time.Time       `json:"observed_at"`
	ConsentVersion string          `json:"consent_version"`
	Data           json.RawMessage `json:"data"`
	// Browser-only metadata, excluded from the canonical event digest.
	wireID  string
	partial bool
}

type Receipt struct {
	EventID uuid.UUID `json:"event_id"`
	Result  string    `json:"result"`
}

type Status struct {
	LastReceivedAt *time.Time `json:"last_received_at"`
	WidgetVersion  *string    `json:"widget_version"`
}

// ReadEvent rechecks the same browser restrictions at the private boundary.
// Caller authenticates the Core mTLS peer separately.
func (p *Policy) ReadEvent(w http.ResponseWriter, r *http.Request, now time.Time) (Event, error) {
	ev, _, err := p.read(w, r, now)
	return ev, err
}

func (p *Policy) read(w http.ResponseWriter, r *http.Request, now time.Time) (Event, []byte, error) {
	if len(r.Header.Values("Origin")) != 1 || !p.AllowsOrigin(r.Header.Get("Origin")) {
		return Event{}, nil, ErrForbidden
	}
	media, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if r.Method != http.MethodPost || r.URL.RawQuery != "" || r.URL.ForceQuery || len(r.Header.Values("Content-Type")) != 1 ||
		err != nil || media != "application/json" || len(params) > 0 && (len(params) != 1 || !strings.EqualFold(params["charset"], "utf-8")) ||
		len(r.Header.Values("Content-Encoding")) > 0 {
		return Event{}, nil, ErrInvalidRequest
	}
	if r.ContentLength > MaxBody {
		return Event{}, nil, ErrTooLarge
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, MaxBody))
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		return Event{}, nil, ErrTooLarge
	}
	if err != nil {
		return Event{}, nil, ErrInvalidRequest
	}
	ev, err := p.decode(raw, r.Header.Get("Origin"), now)
	return ev, raw, err
}

func responseError(err error) (error, int) {
	code, status := ErrUnavailable, http.StatusServiceUnavailable
	switch {
	case errors.Is(err, ErrInvalidRequest):
		code, status = ErrInvalidRequest, http.StatusBadRequest
	case errors.Is(err, ErrInvalidEvent):
		code, status = ErrInvalidEvent, http.StatusUnprocessableEntity
	case errors.Is(err, ErrTooLarge):
		code, status = ErrTooLarge, http.StatusRequestEntityTooLarge
	case errors.Is(err, ErrForbidden):
		code, status = ErrForbidden, http.StatusForbidden
	case errors.Is(err, ErrConflict):
		code, status = ErrConflict, http.StatusConflict
	case errors.Is(err, ErrRateLimited):
		code, status = ErrRateLimited, http.StatusTooManyRequests
	}
	return code, status
}

// WriteError only emits contract codes, never input, upstream text or IDs.
func WriteError(w http.ResponseWriter, err error) {
	code, status := responseError(err)
	if status == http.StatusServiceUnavailable || status == http.StatusTooManyRequests {
		w.Header().Set("Retry-After", "2")
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]string{"code": code.Error()}})
}
