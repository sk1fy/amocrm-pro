package productplatform

import (
	"context"
	"encoding/json"
	"time"

	"github.com/jackc/pgx/v5"
)

type externalComponent struct {
	State    string     `json:"state"`
	Observed *time.Time `json:"observed_at"`
	Received *time.Time `json:"received_at"`
	Complete *bool      `json:"complete"`
	Error    *string    `json:"error_code"`
	Partial  *time.Time `json:"partial_at"`
}

type externalDetails struct {
	Installation  externalInstallation          `json:"installation"`
	Components    map[string]*externalComponent `json:"components"`
	License       map[string]json.RawMessage    `json:"license"`
	UsersActive   *int                          `json:"users_active"`
	UsersTotal    *int                          `json:"users_total"`
	WidgetsActive *int                          `json:"widgets_active"`
	Attempts      json.RawMessage               `json:"attempts"`
	History       []json.RawMessage             `json:"history"`
}

func (m managerHTTP) details(ctx context.Context, tx pgx.Tx, item externalInstallation) (externalDetails, error) {
	out := externalDetails{Installation: item, UsersActive: item.UsersActive, Components: map[string]*externalComponent{}, License: map[string]json.RawMessage{}}
	for _, key := range []string{"account", "users", "widgets", "license"} {
		out.Components[key] = &externalComponent{State: "unknown"}
	}
	id := item.ExternalAccount
	rows, err := tx.Query(ctx, `SELECT component,slot,observed_at,received_at,
 CASE WHEN component='license' OR slot='error' THEN value ELSE 'null'::jsonb END,
 CASE WHEN component='users' AND slot='full' THEN jsonb_array_length(value->'items') END
 FROM platform_external.observations WHERE external_id=$1 AND attempt_id IS NULL
 ORDER BY least(observed_at,received_at),received_at,event_id`, id)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var component, slot string
		var observed, received time.Time
		var value json.RawMessage
		var total *int
		if err = rows.Scan(&component, &slot, &observed, &received, &value, &total); err != nil {
			return out, err
		}
		c := out.Components[component]
		observed, received = observed.UTC(), received.UTC()
		if slot == "error" {
			if err = json.Unmarshal(value, &c.Error); err != nil {
				return out, err
			}
			continue
		}
		complete := slot != "partial"
		if !complete {
			c.Partial = &observed
			if c.Complete != nil && *c.Complete {
				continue
			}
		}
		c.Observed, c.Received, c.Complete = &observed, &received, &complete
		if component == "license" && string(value) != "null" {
			out.License[slot] = value
		}
		if total != nil {
			out.UsersTotal = total
		}
	}
	if err = rows.Err(); err != nil {
		return out, err
	}
	if pay, ok := out.License["pay_type"]; ok && string(pay) != `"trial"` {
		delete(out.License, "trial_end")
	}
	for _, c := range out.Components {
		switch {
		case c.Observed == nil && c.Error != nil:
			c.State = "unavailable"
		case c.Observed == nil:
			c.State = "unknown"
		case c.Error != nil || time.Since(*c.Observed) >= m.options.External.FreshFor:
			c.State = "stale"
		case c.Partial != nil:
			c.State = "partial"
		default:
			c.State = "fresh"
		}
	}
	if full := out.Components["widgets"].Complete; full != nil && *full {
		list, err := externalList(ctx, tx, id, "widgets", "", true, 1, 1)
		if err != nil {
			return out, err
		}
		out.WidgetsActive = &list.Total
	}
	err = tx.QueryRow(ctx, `SELECT COALESCE(jsonb_agg(to_jsonb(t)),'[]'::jsonb) FROM (
 SELECT started_at,installed_at,mode FROM platform_external.attempts WHERE external_id=$1 AND (installed_at IS NOT NULL OR
 (started_at IS NOT NULL AND NOT expired AND first_at>statement_timestamp()-interval '24 hours'))
 ORDER BY first_at DESC,id DESC LIMIT 25) t`, id).Scan(&out.Attempts)
	if err != nil {
		return out, err
	}
	history, err := externalHistoryPage(ctx, tx, id, 1, 25)
	out.History = history.Items
	return out, err
}
