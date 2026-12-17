// Package platformlifecycle defines the Core-to-Platform V1 wire values.
package platformlifecycle

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"regexp"
	"strconv"
	"time"

	"github.com/google/uuid"
)

const (
	EventsPath       = "/internal/platform/v1/core-events"
	CoreIdentity     = "spiffe://amocrm-pro/core"
	PlatformIdentity = "spiffe://amocrm-pro/platform"
	MaxBody          = 8192
	MaxPosition      = 9007199254740991
)

type Kind string

const (
	Installed            Kind = "installed"
	Reauthorized         Kind = "reauthorized"
	Uninstalled          Kind = "uninstalled"
	Reinstalled          Kind = "reinstalled"
	AuthorizationChanged Kind = "authorization_changed"
)

type Authorization string

const (
	Authorized     Authorization = "authorized"
	ReauthRequired Authorization = "reauth_required"
	Disabled       Authorization = "disabled"
	Unknown        Authorization = "unknown"
)

// OAuthSource records the verified callback shape that authorized the
// installation. Older Core versions omit it.
const (
	OAuthSourceState      = "state"
	OAuthSourceFromWidget = "from_widget"
	OAuthSourcePrivate    = "private_install"
)

// Disconnect hook reasons are not signed and never prove removal by
// themselves. Unknown values are normalized before storage.
const (
	HookReasonIntegrationUninstalled     = "integration_uninstalled"
	HookReasonLastAdminUserAccessRevoked = "last_admin_user_access_revoked"
	HookReasonUnknown                    = "unknown"
	HookReasonMissing                    = "missing"
)

func ValidHookReason(value string) bool {
	switch value {
	case HookReasonIntegrationUninstalled, HookReasonLastAdminUserAccessRevoked, HookReasonUnknown, HookReasonMissing:
		return true
	}
	return false
}

func ValidOAuthSource(value string) bool {
	switch value {
	case OAuthSourceState, OAuthSourceFromWidget, OAuthSourcePrivate:
		return true
	}
	return false
}

var oauthAccountDomain = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?\.(?:amocrm\.ru|amocrm\.com|kommo\.com)$`)

func ValidOAuthAccountDomain(host string) bool {
	return oauthAccountDomain.MatchString(host)
}

type Event struct {
	AccountDomain string        `json:"account_domain,omitempty"`
	InstalledBy   string        `json:"installed_by,omitempty"`
	Version       int           `json:"schema_version"`
	Account       string        `json:"amo_account_id"`
	Integration   uuid.UUID     `json:"integration_id"`
	Installation  uuid.UUID     `json:"core_installation_id"`
	ID            uuid.UUID     `json:"event_id"`
	Kind          Kind          `json:"kind"`
	OccurredAt    time.Time     `json:"occurred_at"`
	Generation    int64         `json:"generation"`
	Sequence      int64         `json:"sequence"`
	Authorization Authorization `json:"authorization,omitempty"`
	Evidence      Evidence      `json:"evidence"`
	OAuthSource   string        `json:"oauth_source,omitempty"`
	ReceivedAt    *time.Time    `json:"received_at,omitempty"`
	CheckID       *uuid.UUID    `json:"check_id,omitempty"`
	HookReason    string        `json:"hook_reason,omitempty"`
}

type Evidence struct {
	Source string    `json:"source"`
	ID     uuid.UUID `json:"ref"`
}

type Receipt struct {
	EventID uuid.UUID `json:"event_id"`
	State   string    `json:"state"`
}

func AccountID(raw string) (int64, error) {
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || id < 1 || strconv.FormatInt(id, 10) != raw {
		return 0, errors.New("invalid amoCRM account ID")
	}
	return id, nil
}

func DecodeEvent(raw []byte) (Event, error) {
	var event Event
	if err := Decode(raw, &event); err != nil {
		return event, err
	}
	if _, err := AccountID(event.Account); err != nil {
		return event, err
	}
	if event.Version != 1 || event.Integration == uuid.Nil || event.Installation == uuid.Nil || event.ID == uuid.Nil ||
		event.OccurredAt.IsZero() || event.Generation < 1 || event.Generation > event.Sequence ||
		event.Sequence > MaxPosition || event.Evidence.ID == uuid.Nil {
		return event, errors.New("invalid lifecycle event")
	}
	if event.InstalledBy != "" {
		if _, err := AccountID(event.InstalledBy); err != nil || (event.Kind != Installed && event.Kind != Reinstalled) {
			return event, errors.New("invalid installer identity")
		}
	}
	var source string
	switch event.Kind {
	case Installed, Reauthorized, Reinstalled:
		source = "core_oauth"
	case Uninstalled:
		source = "core_uninstall"
	case AuthorizationChanged:
		source = "core_policy"
		switch event.Authorization {
		case Authorized, ReauthRequired, Disabled, Unknown:
		default:
			return event, errors.New("invalid authorization")
		}
	default:
		return event, errors.New("unknown lifecycle event kind")
	}
	if event.Evidence.Source != source || (event.Kind != AuthorizationChanged && event.Authorization != "") {
		return event, errors.New("invalid lifecycle evidence or authorization")
	}
	if event.OAuthSource != "" {
		if (event.Kind != Installed && event.Kind != Reauthorized && event.Kind != Reinstalled) ||
			!ValidOAuthSource(event.OAuthSource) {
			return event, errors.New("invalid OAuth source")
		}
	}
	if event.AccountDomain != "" && (source != "core_oauth" || !ValidOAuthAccountDomain(event.AccountDomain)) {
		return event, errors.New("invalid OAuth account domain")
	}
	if event.ReceivedAt != nil {
		if event.Kind != Uninstalled || event.ReceivedAt.IsZero() || event.OccurredAt.Before(*event.ReceivedAt) {
			return event, errors.New("invalid disconnect receipt time")
		}
	}
	if event.CheckID != nil && *event.CheckID == uuid.Nil {
		return event, errors.New("invalid check identity")
	}
	if event.HookReason != "" {
		if event.Kind != Uninstalled || !ValidHookReason(event.HookReason) {
			return event, errors.New("invalid disconnect hook reason")
		}
	}
	return event, nil
}

func Decode(raw []byte, target any) error {
	if len(raw) > MaxBody {
		return errors.New("payload size exceeds limit")
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return err
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return errors.New("trailing JSON data")
	}
	return nil
}
