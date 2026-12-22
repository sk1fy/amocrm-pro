package sona

import (
	"bytes"
	"encoding/json"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/sk1fy/amocrm-pro/internal/serviceapi"
)

var (
	phonePattern = regexp.MustCompile(`^\+7[0-9]{10}$`)
	utcPattern   = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}(?:\.[0-9]{1,9})?(?:Z|\+00:00)$`)
)

type object map[string]any

// Decode exact field names instead of the case-insensitive struct matching
// of encoding/json. No object in the protocol has more than nine keys, or
// goes deeper than event.data.items[i].
func readValue(dec *json.Decoder, depth int) (any, error) {
	token, err := dec.Token()
	if err != nil {
		return nil, ErrInvalidRequest
	}
	if token == nil || depth > 4 {
		return nil, ErrInvalidEvent
	}
	switch token {
	case json.Delim('{'):
		if depth != 0 && depth != 1 && depth != 3 {
			return nil, ErrInvalidEvent
		}
		val := make(object)
		for dec.More() {
			k, err := dec.Token()
			key, ok := k.(string)
			if err != nil || !ok || val[key] != nil {
				return nil, ErrInvalidRequest
			}
			if len(val) >= 9 {
				return nil, ErrInvalidEvent
			}
			val[key], err = readValue(dec, depth+1)
			if err != nil {
				return nil, err
			}
		}
		_, err = dec.Token()
		return val, err
	case json.Delim('['):
		if depth != 2 {
			return nil, ErrInvalidEvent
		}
		values := []any{}
		for dec.More() {
			if len(values) >= serviceapi.MaxPublicWidgetCodes {
				return nil, ErrInvalidEvent
			}
			v, err := readValue(dec, depth+1)
			if err != nil {
				return nil, err
			}
			values = append(values, v)
		}
		_, err = dec.Token()
		return values, err
	default:
		return token, nil
	}
}

func (o object) only(fields ...string) bool {
	for k := range o {
		if !slices.Contains(fields, k) {
			return false
		}
	}
	return true
}

func (o object) str(key string) string {
	s, _ := o[key].(string)
	return s
}

func (p *Policy) decode(raw []byte, origin string, now time.Time) (Event, error) {
	if !utf8.Valid(raw) || !json.Valid(raw) {
		return Event{}, ErrInvalidRequest
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	v, err := readValue(dec, 0)
	if err != nil {
		return Event{}, err
	}
	fields, _ := v.(object)
	e := Event{
		Type: fields.str("type"), AmoAccountID: fields.str("amo_account_id"), AmoUserID: fields.str("amo_user_id"),
		Domain: fields.str("domain"), ConsentVersion: fields.str("consent_version"),
	}
	if len(fields) != 9 || e.Domain == "" || e.ConsentVersion != "sona-rakurs-v2" ||
		!positiveID(e.AmoAccountID) || !positiveID(e.AmoUserID) {
		return Event{}, ErrInvalidEvent
	}
	if origin != "https://"+e.Domain {
		return Event{}, ErrForbidden
	}
	e.wireID = fields.str("event_id")
	if e.EventID, err = parseUUID(e.wireID); err != nil {
		return Event{}, err
	}
	if e.AttemptID, err = parseUUID(fields.str("attempt_id")); err != nil || e.EventID == e.AttemptID {
		return Event{}, ErrInvalidEvent
	}
	stamp := fields.str("observed_at")
	e.ObservedAt, err = time.Parse(time.RFC3339Nano, stamp)
	if err != nil || !utcPattern.MatchString(stamp) || e.ObservedAt.Year() == 0 || e.ObservedAt.After(now.Add(5*time.Minute)) {
		return Event{}, ErrInvalidEvent
	}
	e.ObservedAt = e.ObservedAt.UTC()
	data, ok := fields["data"].(object)
	if !ok || !p.validData(e.Type, data) {
		return Event{}, ErrInvalidEvent
	}
	e.partial = data["complete"] == false
	// Map keys are sorted by the encoder. Keep array order significant.
	e.Data, err = json.Marshal(data)
	return e, err
}

func parseUUID(s string) (uuid.UUID, error) {
	id, err := uuid.Parse(s)
	if err != nil || len(s) != 36 || id.Version() != 4 || id.Variant() != uuid.RFC4122 {
		return uuid.Nil, ErrInvalidEvent
	}
	return id, nil
}

func positiveID(s string) bool {
	n, err := strconv.ParseInt(s, 10, 64)
	return err == nil && n > 0 && strconv.FormatInt(n, 10) == s
}

func cleanString(s string) bool {
	return s != "" && strings.TrimSpace(s) == s && !strings.ContainsFunc(s, unicode.IsControl)
}

func (p *Policy) validData(kind string, d object) bool {
	switch kind {
	case "activation.started":
		name := d.str("name")
		return len(d) == 2 && cleanString(name) && utf8.RuneCountInString(name) <= 512 && phonePattern.MatchString(d.str("phone"))
	case "installation.observed":
		return d.only("stage", "mode", "version") && d.str("stage") == "installed" &&
			(d.str("mode") == "new" || d.str("mode") == "existing") && validVersion(d)
	case "account":
		if !d.only("name", "timezone") || !cleanString(d.str("name")) {
			return false
		}
		if d["timezone"] == nil {
			return true
		}
		tz := d.str("timezone")
		if tz == "" || len(tz) > 128 || tz == "Local" || strings.Contains(tz, "..") {
			return false
		}
		_, err := time.LoadLocation(tz)
		return err == nil
	case "users", "widgets":
		return p.validList(kind, d)
	case "license":
		return validLicense(d)
	case "usage":
		return len(d) == 1 && d.str("feature") == "sona_result_viewed"
	case "source_error":
		return len(d) == 2 && slices.Contains([]string{"account", "users", "license", "widgets"}, d.str("component")) &&
			slices.Contains([]string{"forbidden", "timeout", "incomplete", "unavailable"}, d.str("reason"))
	}
	return false
}

func validVersion(d object) bool {
	return d["version"] == nil || cleanString(d.str("version"))
}

func (p *Policy) validList(kind string, d object) bool {
	complete, hasFlag := d["complete"].(bool)
	items, hasItems := d["items"].([]any)
	if !hasFlag || !hasItems {
		return false
	}
	if kind == "users" {
		if len(d) != 2 || len(items) > 1000 {
			return false
		}
	} else if len(d) != 3 || d.str("catalog_version") != p.catalogVersion {
		return false
	}
	seen := make(map[string]bool, len(items))
	for _, row := range items {
		item, ok := row.(object)
		if !ok {
			return false
		}
		var key string
		if kind == "users" {
			key = item.str("id")
			if !positiveID(key) || !cleanString(item.str("name")) || !item.only("id", "name", "is_active", "is_admin") {
				return false
			}
			for _, flag := range []string{"is_active", "is_admin"} {
				if _, ok := item[flag].(bool); !ok && (complete || item[flag] != nil) {
					return false
				}
			}
		} else {
			key = item.str("code")
			if _, ok := item["is_active_in_account"].(bool); !ok || !p.codes[key] ||
				!item.only("code", "is_active_in_account", "version") || !validVersion(item) {
				return false
			}
		}
		if seen[key] {
			return false
		}
		seen[key] = true
	}
	return true
}

func validLicense(d object) bool {
	for k, value := range d {
		switch k {
		case "tariff_id", "trial_end", "paid_till":
			n, ok := value.(json.Number)
			i, err := n.Int64()
			if !ok || err != nil || i <= 0 || i > 9007199254740991 || (k != "tariff_id" && i > 253402300799) {
				return false
			}
		case "tariffName", "pay_type":
			v := d.str(k)
			if !cleanString(v) || len(v) > 512 || (k == "pay_type" && len(v) > 64) {
				return false
			}
		default:
			return false
		}
	}
	return len(d) > 0
}
