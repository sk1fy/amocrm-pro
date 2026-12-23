package productplatform

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

func registerExternalManagers(mux *http.ServeMux, m managerHTTP) {
	for _, route := range []struct {
		path   string
		handle func(http.ResponseWriter, *http.Request, managerEnvelope)
	}{
		{"external-installations/{id}", m.readExternal},
		{"external-accounts/{id}", m.readExternal},
		{"external-accounts/{id}/users", m.readExternal},
		{"external-accounts/{id}/widgets", m.readExternal},
		{"external-accounts/{id}/history", m.readExternal},
		{"accounts/{id}/external-installations", m.readExternal},
		{"widget-directory/installations", m.externalDirectory},
		{"widget-directory/accounts", m.externalDirectory},
	} {
		mux.HandleFunc("GET "+managerPath+route.path, managerAuthorized("clients.read", false, route.handle))
	}
	mux.HandleFunc("POST "+managerPath+"widget-directory/accounts/search", managerAuthorized("clients.read", false, m.externalDirectory))
	mux.HandleFunc("PUT "+managerPath+"external-installations/{id}/review", managerAuthorized("clients.write", true, m.reviewExternal))
	mux.HandleFunc("GET "+managerPath+"products/{id}/external-metrics", managerAuthorized("stats.read", false, m.externalMetrics))
}

func (m managerHTTP) externalAllowed(a managerActor) bool {
	return m.options.External != nil && m.options.External.Readers[a.Subject]
}

type externalContact struct {
	Name  string `json:"name"`
	Phone string `json:"phone"`
}

type externalInstallation struct {
	Source            string             `json:"source"`
	ID                uuid.UUID          `json:"id"`
	ExternalAccount   uuid.UUID          `json:"external_account_id"`
	Account           *uuid.UUID         `json:"account_id"`
	AmoAccount        string             `json:"amo_account_id"`
	Domain            string             `json:"account_domain"`
	Name              *string            `json:"account_name"`
	Zone              *string            `json:"timezone"`
	Product           uuid.UUID          `json:"product_id"`
	ProductCode       string             `json:"product_code"`
	ProductName       string             `json:"product_name"`
	ProductLine       string             `json:"product_line"`
	Status            string             `json:"status"`
	Trust             string             `json:"trust"`
	Link              string             `json:"link_state"`
	Started           *time.Time         `json:"started_at"`
	Installed         *time.Time         `json:"installed_observed_at"`
	LastInstalled     *time.Time         `json:"last_installed_at"`
	StartedObserved   *time.Time         `json:"started_observed_at"`
	InstalledObserved *time.Time         `json:"first_installed_observed_at"`
	Received          time.Time          `json:"last_received_at"`
	Mode              *string            `json:"mode"`
	WidgetVersion     *string            `json:"widget_version"`
	Contact           *externalContact   `json:"contact"`
	Review            installationReview `json:"review"`
	Version           int64              `json:"version"`
	UsageDays         int                `json:"usage_days"`
	UsersActive       *int               `json:"users_active"`
	TariffName        *string            `json:"tariff_name"`
	TrialEnd          *int64             `json:"trial_end"`
	expires           *time.Time
	candidate         *uuid.UUID
}

const externalRows = `SELECT d.installation_id,d.external_id,d.candidate_id,d.amo_account_id::text,d.domain,d.account_name,d.timezone,
 d.product_id,d.product_name,d.link_state,d.started_at,d.installed_at,d.last_installed_at,d.started_observed_at,d.installed_observed_at,
 d.last_received_at,d.mode,d.widget_version,d.name,d.phone,d.reviewed_by,d.reviewed_at,d.version,d.users_active,d.tariff_name,d.trial_end,
 (SELECT count(*) FROM platform_external.usage_days u WHERE u.external_id=d.external_id AND u.attempt_id IS NULL
 AND u.day BETWEEN (transaction_timestamp() AT TIME ZONE 'UTC')::date-($2::int-1) AND (transaction_timestamp() AT TIME ZONE 'UTC')::date),
 CASE WHEN d.installed_at IS NULL THEN d.first_at+interval '24 hours' END
 FROM platform_external.directory d WHERE d.product_id=$1 `

func scanExternal(row pgx.Row) (externalInstallation, error) {
	var item externalInstallation
	var name, phone *string
	err := row.Scan(&item.ID, &item.ExternalAccount, &item.candidate, &item.AmoAccount, &item.Domain, &item.Name, &item.Zone, &item.Product,
		&item.ProductName, &item.Link, &item.Started, &item.Installed, &item.LastInstalled, &item.StartedObserved, &item.InstalledObserved,
		&item.Received, &item.Mode, &item.WidgetVersion, &name, &phone, &item.Review.By, &item.Review.At, &item.Version, &item.UsersActive, &item.TariffName, &item.TrialEnd, &item.UsageDays, &item.expires)
	if err != nil {
		return item, accountReadError(err)
	}
	if item.Link == "verified" {
		item.Account = item.candidate
	}
	item.Source, item.ProductCode, item.ProductLine, item.Trust = "widget_browser", "sona_a5x", "FREE", "unverified"
	item.Status = "started"
	if item.Installed != nil {
		item.Status = "installed_reported"
	}
	if name != nil && phone != nil {
		item.Contact = &externalContact{*name, *phone}
	}
	item.Review.Reviewed = item.Review.By != nil
	return item, nil
}

func (m managerHTTP) externalRow(ctx context.Context, tx pgx.Tx, id uuid.UUID, suffix string) (externalInstallation, error) {
	return scanExternal(tx.QueryRow(ctx, externalRows+suffix, m.options.External.Product, m.options.WidgetObservationDays, id))
}

func (m managerHTTP) readExternal(w http.ResponseWriter, r *http.Request, env managerEnvelope) {
	if !m.externalAllowed(env.Actor) {
		writeManagerStoreError(w, env.RequestID, errManagerPermission)
		return
	}
	id, err := managerUUID(r.PathValue("id"))
	if err != nil {
		writeManagerError(w, 400, "validation_failed", env.RequestID, 0)
		return
	}
	ctx := r.Context()
	tx, err := m.store.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		writeManagerStoreError(w, env.RequestID, err)
		return
	}
	defer func() { _ = tx.Rollback(ctx) }()
	body, err := m.externalResource(ctx, tx, id, r)
	if err == nil {
		err = tx.Commit(ctx)
	}
	if errors.Is(err, errManagerInput) {
		writeManagerError(w, 400, "validation_failed", env.RequestID, 0)
		return
	}
	if err != nil {
		writeManagerStoreError(w, env.RequestID, err)
		return
	}
	writeLifecycleJSON(w, 200, body)
}

func (m managerHTTP) externalResource(ctx context.Context, tx pgx.Tx, id uuid.UUID, r *http.Request) (any, error) {
	path := r.URL.Path
	key := managerPath + "external-accounts/" + id.String()
	if path == managerPath+"accounts/"+id.String()+"/external-installations" {
		if r.URL.RawQuery != "" {
			return nil, errManagerInput
		}
		row, err := m.externalRow(ctx, tx, id, ` AND d.installed_at IS NOT NULL AND d.candidate_id=$3 AND d.link_state='verified'`)
		items := []externalInstallation{}
		if err == nil {
			items = append(items, row)
		} else if !errors.Is(err, errManagerNotFound) {
			return nil, err
		}
		return map[string]any{"items": items}, nil
	}
	predicate := ` AND d.external_id=$3 AND d.installed_at IS NOT NULL`
	byInstallation := path == managerPath+"external-installations/"+id.String()
	if byInstallation {
		predicate = ` AND d.installation_id=$3`
	}
	row, err := m.externalRow(ctx, tx, id, predicate)
	if err != nil {
		return nil, err
	}
	if path == key || byInstallation {
		if r.URL.RawQuery != "" {
			return nil, errManagerInput
		}
		return m.details(ctx, tx, row)
	}
	query, err := boundedAccountQuery(r.URL.RawQuery)
	if err != nil {
		return nil, errManagerInput
	}
	limit, page := 25, 1
	filter := "all"
	exclude := false
	for k, v := range query {
		if len(v) != 1 {
			return nil, errManagerInput
		}
		switch k {
		case "limit":
			limit, err = accountInteger(v[0], 1, 100)
		case "page":
			page, err = accountInteger(v[0], 1, 1000000)
		case "filter":
			if path != key+"/users" {
				return nil, errManagerInput
			}
			switch v[0] {
			case "all", "active", "inactive", "admins":
				filter = v[0]
			default:
				return nil, errManagerInput
			}
		case "exclude_ours":
			if path != key+"/widgets" || (v[0] != "true" && v[0] != "false") {
				return nil, errManagerInput
			}
			exclude = v[0] == "true"
		default:
			return nil, errManagerInput
		}
		if err != nil {
			return nil, errManagerInput
		}
	}
	if path == key+"/history" {
		return externalHistoryPage(ctx, tx, id, page, limit)
	}
	component := "users"
	if path == key+"/widgets" {
		component = "widgets"
	}
	return externalList(ctx, tx, id, component, filter, exclude, page, limit)
}

type externalPage struct {
	Items []json.RawMessage `json:"items"`
	Total int               `json:"total"`
}

func externalList(ctx context.Context, tx pgx.Tx, id uuid.UUID, component, filter string, exclude bool, page, limit int) (externalPage, error) {
	var out externalPage
	err := tx.QueryRow(ctx, `WITH snapshot AS (
 SELECT value FROM platform_external.observations WHERE external_id=$1 AND attempt_id IS NULL AND component=$2
 AND slot IN ('full','partial') ORDER BY slot='full' DESC LIMIT 1
 ), selected AS (
 SELECT CASE WHEN $2='users' AND char_length(item->>'name')>512
 THEN jsonb_set(item,'{name}',to_jsonb(left(item->>'name',511)||'…'))
 WHEN $2='widgets' AND octet_length(item->>'version')>64 THEN item-'version'
 ELSE item END AS item,row_number() OVER (ORDER BY ord) AS n FROM snapshot,
 jsonb_array_elements(value->'items') WITH ORDINALITY t(item,ord)
 WHERE ($2='users' AND CASE $3::text WHEN 'active' THEN item->>'is_active'='true'
 WHEN 'inactive' THEN item->>'is_active'='false' WHEN 'admins' THEN item->>'is_admin'='true' ELSE true END)
 OR ($2='widgets' AND item->>'is_active_in_account'='true' AND (NOT $4 OR NOT EXISTS
 (SELECT FROM platform_lifecycle.products p WHERE p.code=item->>'code')))
 )
 SELECT count(*),COALESCE(jsonb_agg(item ORDER BY n) FILTER(WHERE n>$5 AND n<=$6),'[]'::jsonb) FROM selected`,
		id, component, filter, exclude, (page-1)*limit, page*limit).Scan(&out.Total, &out.Items)
	return out, err
}

func externalHistoryPage(ctx context.Context, tx pgx.Tx, id uuid.UUID, page, limit int) (externalPage, error) {
	var out externalPage
	err := tx.QueryRow(ctx, `WITH selected AS (
 SELECT kind,component,actor_id,observed_at,received_at,row_number() OVER (ORDER BY received_at DESC,id DESC) AS n
 FROM platform_external.history WHERE external_id=$1)
 SELECT count(*),COALESCE(jsonb_agg(to_jsonb(s)-'n' ORDER BY n) FILTER(WHERE n>$2 AND n<=$3),'[]'::jsonb) FROM selected s`, id, (page-1)*limit, page*limit).Scan(&out.Total, &out.Items)
	return out, err
}
