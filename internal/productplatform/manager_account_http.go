package productplatform

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
)

type accountCapability struct {
	Action         string   `json:"action"`
	Allowed        bool     `json:"allowed"`
	ReasonCodes    []string `json:"reason_codes"`
	RequiredGrants []string `json:"required_grants"`
}

func (m managerHTTP) accounts(w http.ResponseWriter, r *http.Request, env managerEnvelope) {
	f, rawCursor, err := parseAccountFilters(r.URL.RawQuery)
	if err != nil {
		writeManagerError(w, http.StatusBadRequest, "validation_failed", env.RequestID, 0)
		return
	}
	m.writeAccounts(w, r, env, f, rawCursor)
}

func (m managerHTTP) writeAccounts(w http.ResponseWriter, r *http.Request, env managerEnvelope, f accountFilters, rawCursor string) {
	var after accountSeek
	var err error
	queryHash := f.hash()
	if rawCursor != "" {
		after, err = m.options.parseAccountCursor(rawCursor, env.Actor, queryHash)
		if err != nil {
			writeManagerStoreError(w, env.RequestID, err)
			return
		}
	}
	page, next, err := m.store.listAccounts(r.Context(), env.Actor, f, after)
	if err != nil {
		if f.Portrait != nil && errors.Is(err, errManagerInput) {
			writeManagerError(w, http.StatusBadRequest, "validation_failed", env.RequestID, 0)
			return
		}
		writeManagerStoreError(w, env.RequestID, err)
		return
	}
	if next.Snapshot != uuid.Nil {
		cursor := m.options.accountCursor(next, env.Actor, queryHash)
		page.Next = &cursor
	}
	writeLifecycleJSON(w, http.StatusOK, page)
}

func parseAccountFilters(raw string) (accountFilters, string, error) {
	f := accountFilters{Limit: 25, Sort: "amo_account_id"}
	query, err := boundedAccountQuery(raw)
	if err != nil {
		return f, "", err
	}
	values := query["classification"]
	if len(values) > 30 {
		return f, "", errManagerInput
	}
	for _, value := range values {
		if !managerText(value, 1, 200) {
			return f, "", errManagerInput
		}
	}
	slices.Sort(values)
	f.Classification = slices.Compact(values)
	delete(query, "classification")
	var cursor string
	for key, entries := range query {
		if len(entries) != 1 || !managerText(entries[0], 1, 200) && !(key == "q" && entries[0] == "") {
			return f, "", errManagerInput
		}
		value := entries[0]
		switch key {
		case "q":
			f.Q = strings.TrimSpace(value)
		case "cursor":
			cursor = value
		case "limit":
			f.Limit, err = accountInteger(value, 1, 100)
		case "page":
			f.Page, err = accountInteger(value, 1, accountSnapshotRows)
		case "data_group":
			switch value {
			case "receiving", "no_data", "blocked", "trial", "expired":
				f.DataGroup = value
			default:
				err = errManagerInput
			}
		case "tariff":
			switch value {
			case "FREE", "TOP", "PRO", "trial":
				f.Tariff = value
			default:
				err = errManagerInput
			}
		case "renewal_channel":
			switch value {
			case "direct", "partner":
				f.RenewalChannel = value
			default:
				err = errManagerInput
			}
		case "product_id":
			var id uuid.UUID
			id, err = managerUUID(value)
			f.Product = &id
		case "activation_episode_id":
			var id uuid.UUID
			id, err = managerUUID(value)
			f.ActivationEpisode = &id
		case "license_before":
			var when time.Time
			when, err = time.Parse(time.RFC3339Nano, value)
			utc := when.UTC()
			f.LicenseBefore = &utc
		case "license_from", "license_to":
			err = validateAccountDate(value)
			if key == "license_from" {
				f.LicenseFrom = value
			} else {
				f.LicenseTo = value
			}
		case "active_users_min", "active_users_max":
			var n int
			n, err = accountInteger(value, 0, 2147483647)
			if key == "active_users_min" {
				f.UsersMin = &n
			} else {
				f.UsersMax = &n
			}
		case "sort":
			switch value {
			case "amo_account_id", "current_domain", "display_name", "license_until", "-license_until":
				f.Sort = value
			default:
				err = errManagerInput
			}
		default:
			err = errManagerInput
		}
		if err != nil {
			return f, "", errManagerInput
		}
	}
	if f.UsersMin != nil && f.UsersMax != nil && *f.UsersMin > *f.UsersMax {
		return f, "", errManagerInput
	}
	if accountDateRangeReversed(f.LicenseFrom, f.LicenseTo) {
		return f, "", errManagerInput
	}
	if f.Page != 0 && cursor == "" {
		return f, "", errManagerInput
	}
	return f, cursor, nil
}

func validateAccountDate(raw string) error {
	day, err := time.Parse(time.DateOnly, raw)
	if err != nil || day.Year() < 1 || day.Format(time.DateOnly) != raw {
		return errManagerInput
	}
	return nil
}

func accountDateRangeReversed(from, to string) bool {
	return from != "" && to != "" && from > to
}

func boundedAccountQuery(raw string) (url.Values, error) {
	if len(raw) > 4096 {
		return nil, errManagerInput
	}
	return url.ParseQuery(raw)
}

func accountInteger(raw string, minimum, maximum int) (int, error) {
	value, err := strconv.Atoi(raw)
	if err != nil || value < minimum || value > maximum || strconv.Itoa(value) != raw {
		return 0, errManagerInput
	}
	return value, nil
}

func (o ManagerOptions) accountCursor(seek accountSeek, actor managerActor, query [32]byte) string {
	var body [20]byte
	copy(body[:16], seek.Snapshot[:])
	binary.BigEndian.PutUint32(body[16:], uint32(seek.Ordinal))
	return base64.RawURLEncoding.EncodeToString(append(body[:], o.routeCursorMAC("platform-accounts-v1", body[:], actor, query)...))
}

func (o ManagerOptions) parseAccountCursor(raw string, actor managerActor, query [32]byte) (accountSeek, error) {
	body, err := managerBase64(raw)
	if err != nil || len(body) != 52 || !hmac.Equal(body[20:], o.routeCursorMAC("platform-accounts-v1", body[:20], actor, query)) {
		return accountSeek{}, errManagerCursor
	}
	seek := accountSeek{Snapshot: uuid.UUID(body[:16]), Ordinal: int(binary.BigEndian.Uint32(body[16:20]))}
	if seek.Snapshot == uuid.Nil || seek.Ordinal < 1 || seek.Ordinal >= accountSnapshotRows {
		return accountSeek{}, errManagerCursor
	}
	return seek, nil
}

func (m managerHTTP) account(w http.ResponseWriter, r *http.Request, env managerEnvelope) {
	id, err := managerUUID(r.PathValue("id"))
	if err != nil || r.URL.RawQuery != "" {
		writeManagerError(w, http.StatusBadRequest, "validation_failed", env.RequestID, 0)
		return
	}
	refresh := accountCapability{Action: "account.refresh", Allowed: m.accountGateway && env.Actor.Grants["clients.write"],
		RequiredGrants: []string{"clients.write"}, ReasonCodes: []string{}}
	if !env.Actor.Grants["clients.write"] {
		refresh.ReasonCodes = append(refresh.ReasonCodes, "permission_denied")
	}
	if !m.accountGateway {
		refresh.ReasonCodes = append(refresh.ReasonCodes, "source_unavailable")
	}
	capabilities := []accountCapability{refresh}
	for _, action := range []string{profileCommandKind, portraitCommandKind, portraitAuditCommandKind, renewalCommandKind, subscriptionCommandKind} {
		grant := commandGrant(action)
		capability := accountCapability{Action: action, Allowed: env.Actor.Grants[grant],
			RequiredGrants: []string{grant}, ReasonCodes: []string{}}
		if !capability.Allowed {
			capability.ReasonCodes = append(capability.ReasonCodes, "permission_denied")
		}
		capabilities = append(capabilities, capability)
	}
	var origin string
	if env.Actor.Grants["clients.write"] {
		origin = m.options.CorePublicOrigin
	}
	var body json.RawMessage
	var version int64
	if managerLifecycleEnabled(r, env) {
		body, version, err = readAccountDetailConfigured(r.Context(), m.store.pool, id, capabilities, origin, m.options.freeWidgetConfig())
	} else {
		body, version, err = readAccountDetailWithReauthorization(r.Context(), m.store.pool, id, capabilities, origin)
	}
	if err != nil {
		writeManagerStoreError(w, env.RequestID, err)
		return
	}
	etag := managerETag(version)
	writeManagerLifecycleOutcome(w, r, env, managerOutcome{status: http.StatusOK, etag: &etag, body: body})
}

func (m managerHTTP) crmUsers(w http.ResponseWriter, r *http.Request, env managerEnvelope) {
	id, idErr := managerUUID(r.PathValue("id"))
	values, err := boundedAccountQuery(r.URL.RawQuery)
	if err != nil || idErr != nil {
		writeManagerError(w, http.StatusBadRequest, "validation_failed", env.RequestID, 0)
		return
	}
	var filters = map[string]*bool{"active": nil, "admin": nil}
	for key, entries := range values {
		if _, known := filters[key]; !known || len(entries) != 1 || entries[0] != "true" && entries[0] != "false" {
			writeManagerError(w, http.StatusBadRequest, "validation_failed", env.RequestID, 0)
			return
		}
		value := entries[0] == "true"
		filters[key] = &value
	}
	body, err := m.store.accountCRMUsers(r.Context(), id, filters["active"], filters["admin"])
	if err != nil {
		writeManagerStoreError(w, env.RequestID, err)
		return
	}
	writeLifecycleJSON(w, http.StatusOK, body)
}

func (m managerHTTP) licenseHistory(w http.ResponseWriter, r *http.Request, env managerEnvelope) {
	id, idErr := managerUUID(r.PathValue("id"))
	values, err := boundedAccountQuery(r.URL.RawQuery)
	if err != nil || idErr != nil {
		writeManagerError(w, http.StatusBadRequest, "validation_failed", env.RequestID, 0)
		return
	}
	filters := url.Values{"limit": {"25"}}
	limit := 25
	var cursor string
	for key, entries := range values {
		if len(entries) != 1 {
			writeManagerError(w, http.StatusBadRequest, "validation_failed", env.RequestID, 0)
			return
		}
		value := entries[0]
		switch key {
		case "limit":
			limit, err = accountInteger(value, 1, 100)
		case "from", "to":
			err = validateAccountDate(value)
		case "cursor":
			cursor = value
			continue
		default:
			err = errManagerInput
		}
		if err != nil {
			writeManagerError(w, http.StatusBadRequest, "validation_failed", env.RequestID, 0)
			return
		}
		filters.Set(key, value)
	}
	if accountDateRangeReversed(filters.Get("from"), filters.Get("to")) {
		writeManagerError(w, http.StatusBadRequest, "validation_failed", env.RequestID, 0)
		return
	}
	hash := sha256.Sum256([]byte(id.String() + "?" + filters.Encode()))
	var seek licenseHistorySeek
	if cursor != "" {
		seek, err = m.options.parseLicenseHistoryCursor(cursor, env.Actor, hash)
		if err != nil {
			writeManagerStoreError(w, env.RequestID, err)
			return
		}
	}
	page, next, err := m.store.readLicenseHistory(r.Context(), id, filters.Get("from"), filters.Get("to"), limit, seek)
	if err != nil {
		writeManagerStoreError(w, env.RequestID, err)
		return
	}
	if next.id != uuid.Nil {
		value := m.options.licenseHistoryCursor(next, env.Actor, hash)
		page.Next = &value
	}
	page.QueryHash = hex.EncodeToString(hash[:])
	writeLifecycleJSON(w, http.StatusOK, page)
}

func (m managerHTTP) accountWidgets(w http.ResponseWriter, r *http.Request, env managerEnvelope) {
	id, idErr := managerUUID(r.PathValue("id"))
	values, err := boundedAccountQuery(r.URL.RawQuery)
	if err != nil || idErr != nil {
		writeManagerError(w, http.StatusBadRequest, "validation_failed", env.RequestID, 0)
		return
	}
	filters, cursor, err := parseAccountWidgetFilters(values, id, m.options.zone)
	if err != nil {
		writeManagerError(w, http.StatusBadRequest, "validation_failed", env.RequestID, 0)
		return
	}
	m.writeInstallations(w, r, env, filters, cursor)
}

func parseAccountWidgetFilters(values url.Values, id uuid.UUID, zone *time.Location) (installationFilters, string, error) {
	var lifecycle string
	for key, entries := range values {
		switch key {
		case "state":
			if len(entries) != 1 || entries[0] != "current" && entries[0] != "removed" {
				return installationFilters{}, "", errManagerInput
			}
			lifecycle = entries[0]
		case "cursor", "limit", "product_id":
		default:
			return installationFilters{}, "", errManagerInput
		}
	}
	values.Del("state")
	filters, cursor, err := parseInstallationFilters(values.Encode(), zone)
	filters.Account, filters.Lifecycle = &id, lifecycle
	return filters, cursor, err
}

func (m managerHTTP) refreshAccount(w http.ResponseWriter, r *http.Request, env managerEnvelope) {
	account, accountErr := managerUUID(r.PathValue("id"))
	key, keyErr := managerUUID(singleManagerHeader(r.Header, "Idempotency-Key"))
	contentType, _, _ := mime.ParseMediaType(singleManagerHeader(r.Header, "Content-Type"))
	if accountErr != nil || keyErr != nil || contentType != "application/json" || r.URL.RawQuery != "" {
		writeManagerError(w, http.StatusBadRequest, "validation_failed", env.RequestID, 0)
		return
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 16<<10))
	var input accountRefreshInput
	if err != nil || readManagerObject(raw, map[string]any{"components": &input.Components, "reason": &input.Reason}) != nil || !input.normalize() {
		writeManagerError(w, http.StatusBadRequest, "validation_failed", env.RequestID, 0)
		return
	}
	m.writeAccountRefresh(w, r, env, account, key, input)
}

func (m managerHTTP) writeAccountRefresh(w http.ResponseWriter, r *http.Request, env managerEnvelope, account, key uuid.UUID, input accountRefreshInput) {
	body, err := m.store.refreshAccount(r.Context(), accountRefreshCommand{
		ID: env.Command, Key: key, Account: account, Subject: env.Actor.Subject, Input: input,
	}, m.accountGateway)
	if err != nil {
		writeManagerStoreError(w, env.RequestID, err)
		return
	}
	w.Header().Set("Location", managerPath+"operations/"+env.Command.String())
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusAccepted)
	_, _ = w.Write(body)
}

func (m managerHTTP) operation(w http.ResponseWriter, r *http.Request, env managerEnvelope) {
	id, err := managerUUID(r.PathValue("id"))
	if err != nil || r.URL.RawQuery != "" {
		writeManagerError(w, http.StatusBadRequest, "validation_failed", env.RequestID, 0)
		return
	}
	operation, err := m.store.accountOperation(r.Context(), id, env.Actor.Subject, env.RequestID)
	if errors.Is(err, errManagerNotFound) {
		operation, err = m.store.readDealOperation(r.Context(), id, env.Actor.Subject)
	}
	if err != nil {
		writeManagerStoreError(w, env.RequestID, err)
		return
	}
	writeLifecycleJSON(w, http.StatusOK, operation)
}
