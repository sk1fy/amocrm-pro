package productplatform

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sk1fy/amocrm-pro/internal/sona"
)

type externalAttempt struct {
	Account            uuid.UUID
	User               int64
	First              time.Time
	Started, Installed *time.Time
	Name, Phone        *string
	Expired            bool
}

func (h *ExternalReceiver) record(ctx context.Context, e sona.Event, at time.Time) (sona.Receipt, error) {
	result := sona.Receipt{EventID: e.EventID, Result: "accepted"}
	tx, err := h.pool.Begin(ctx)
	if err != nil {
		return result, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	product := h.options.Product
	account, _ := strconv.ParseInt(e.AmoAccountID, 10, 64)
	user, _ := strconv.ParseInt(e.AmoUserID, 10, 64)
	var bound, blocked bool
	if err = tx.QueryRow(ctx, externalBinding+`,EXISTS(SELECT FROM platform_external.suppressed WHERE product_id=$1 AND amo_account_id=$2)`, product, account).Scan(&bound, &blocked); err != nil {
		return result, err
	}
	if !bound || blocked {
		return result, sona.ErrForbidden
	}
	normalized, err := json.Marshal(e)
	if err != nil {
		return result, err
	}
	digest := sha256.Sum256(normalized)
	tag, err := tx.Exec(ctx, `INSERT INTO platform_external.receipts(product_id,event_id,digest,kind,received_at,result)
 VALUES($1,$2,$3,$4,$5,'accepted') ON CONFLICT DO NOTHING`, product, e.EventID, digest[:], e.Type, at)
	if err != nil {
		return result, err
	}
	if tag.RowsAffected() == 0 {
		var stored []byte
		if err = tx.QueryRow(ctx, `SELECT digest FROM platform_external.receipts WHERE product_id=$1 AND event_id=$2`, product, e.EventID).Scan(&stored); err != nil {
			return result, err
		}
		if !bytes.Equal(stored, digest[:]) {
			return result, sona.ErrConflict
		}
		result.Result = "duplicate"
		return result, tx.Commit(ctx)
	}
	// The account lock serializes concurrent tabs and review commands.
	var id uuid.UUID
	var domain string
	var installed *time.Time
	_, err = tx.Exec(ctx, `INSERT INTO platform_external.accounts(product_id,amo_account_id,domain,last_received_at)
 VALUES($1,$2,$3,$4) ON CONFLICT(product_id,amo_account_id) DO NOTHING`, product, account, e.Domain, at)
	if err != nil {
		return result, err
	}
	err = tx.QueryRow(ctx, `SELECT id,domain,installed_at FROM platform_external.accounts WHERE product_id=$1 AND amo_account_id=$2 FOR UPDATE`, product, account).Scan(&id, &domain, &installed)
	if err != nil {
		return result, err
	}
	if domain != e.Domain {
		return result, sona.ErrInvalidEvent
	}
	_, err = tx.Exec(ctx, `INSERT INTO platform_external.attempts(id,external_id,amo_user_id,consent_version,first_at)
 VALUES($1,$2,$3,$4,$5) ON CONFLICT DO NOTHING`, e.AttemptID, id, user, e.ConsentVersion, at)
	if err != nil {
		return result, err
	}
	var a externalAttempt
	err = tx.QueryRow(ctx, `SELECT external_id,amo_user_id,first_at,started_at,installed_at,name,phone,expired FROM platform_external.attempts WHERE id=$1 FOR UPDATE`, e.AttemptID).Scan(&a.Account, &a.User, &a.First, &a.Started, &a.Installed, &a.Name, &a.Phone, &a.Expired)
	if err != nil {
		return result, err
	}
	if a.Account != id || a.User != user {
		return result, sona.ErrInvalidEvent
	}
	if a.Installed == nil && !at.Before(a.First.Add(24*time.Hour)) && !a.Expired {
		if _, err = tx.Exec(ctx, `UPDATE platform_external.attempts SET name=NULL,phone=NULL,expired=true WHERE id=$1`, e.AttemptID); err != nil {
			return result, err
		}
		if err = clearPending(ctx, tx, e.AttemptID); err != nil {
			return result, err
		}
		a.Expired = true
	}
	fresh, err := applyExternal(ctx, tx, e, at, a, installed != nil)
	if err != nil {
		return result, err
	}
	if !fresh {
		result.Result = "stale"
		_, err = tx.Exec(ctx, `UPDATE platform_external.receipts SET result='stale' WHERE product_id=$1 AND event_id=$2`, product, e.EventID)
	} else if installed == nil || a.Installed != nil || e.Type == "installation.observed" {
		_, err = tx.Exec(ctx, `UPDATE platform_external.accounts SET last_received_at=greatest(last_received_at,$2) WHERE id=$1`, id, at)
	}
	if err != nil {
		return result, err
	}
	return result, tx.Commit(ctx)
}

func applyExternal(ctx context.Context, tx pgx.Tx, e sona.Event, at time.Time, a externalAttempt, installed bool) (bool, error) {
	var data struct {
		Name, Phone, Mode, Version, Component, Reason string
		Complete                                      bool
		Items                                         []struct {
			Active bool `json:"is_active"`
		}
	}
	if err := json.Unmarshal(e.Data, &data); err != nil {
		return false, err
	}
	id := a.Account
	var pending *uuid.UUID
	if a.Installed == nil {
		pending = &e.AttemptID
	}
	var changed bool
	var err error
	kind := e.Type
	component := ""
	// Bound the version exposed to the queue and technical diagnostics.
	if len(data.Version) > 64 {
		data.Version = ""
	}
	if a.Expired && e.Type == "activation.started" {
		return false, nil
	}
	if a.Expired && pending != nil && e.Type != "installation.observed" {
		return false, nil
	}
	switch e.Type {
	case "activation.started":
		if a.Started != nil {
			if a.Name == nil || *a.Name != data.Name || *a.Phone != data.Phone {
				return false, sona.ErrInvalidEvent
			}
			return true, nil
		}
		_, err = tx.Exec(ctx, `UPDATE platform_external.attempts SET name=$2,phone=$3,started_at=$4,started_observed_at=$5 WHERE id=$1`, e.AttemptID, data.Name, data.Phone, at, e.ObservedAt)
		if err == nil && a.Installed != nil {
			_, err = tx.Exec(ctx, `UPDATE platform_external.accounts SET contact_attempt_id=$2,version=version+1
 WHERE id=$1 AND contact_attempt_id IS NULL`, id, e.AttemptID)
		}
		changed = true
	case "installation.observed":
		if a.Installed == nil {
			if _, err = tx.Exec(ctx, `UPDATE platform_external.attempts SET installed_at=$2,mode=$3 WHERE id=$1`, e.AttemptID, at, data.Mode); err != nil {
				return false, err
			}
			if err = publishPending(ctx, tx, id, e.AttemptID); err != nil {
				return false, err
			}
		}
		var contactAttempt *uuid.UUID
		if a.Phone != nil && !a.Expired {
			contactAttempt = &e.AttemptID
		}
		_, err = tx.Exec(ctx, `UPDATE platform_external.accounts SET installed_at=COALESCE(installed_at,$2),
 installed_observed_at=COALESCE(installed_observed_at,$3),last_installed_at=greatest(last_installed_at,$2),
 mode=COALESCE(mode,$4),contact_attempt_id=COALESCE(contact_attempt_id,$6::uuid),
 version=version+CASE WHEN installed_at IS NULL OR (contact_attempt_id IS NULL AND $6::uuid IS NOT NULL) THEN 1 ELSE 0 END,
 widget_version=CASE WHEN $5<>'' AND (version_at IS NULL OR version_at<=$3) THEN $5 ELSE widget_version END,
 version_at=CASE WHEN $5<>'' THEN greatest(version_at,$3) ELSE version_at END WHERE id=$1`,
			id, at, e.ObservedAt, data.Mode, data.Version, contactAttempt)
		changed = !installed
	case "usage":
		tag, usageErr := tx.Exec(ctx, `INSERT INTO platform_external.usage_days(external_id,attempt_id,day) VALUES($1,$2,$3) ON CONFLICT DO NOTHING`, id, pending, e.ObservedAt.UTC().Format(time.DateOnly))
		err = usageErr
		changed = tag.RowsAffected() > 0 && pending == nil
	default:
		component = e.Type
		values := map[string]json.RawMessage{}
		switch e.Type {
		case "license":
			if err = json.Unmarshal(e.Data, &values); err != nil {
				return false, err
			}
			// A tombstone also rejects delayed trial_end packets after trial has ended.
			if pay, ok := values["pay_type"]; ok && string(pay) != `"trial"` {
				values["trial_end"] = json.RawMessage("null")
			}
		case "source_error":
			component = data.Component
			values["error"], _ = json.Marshal(data.Reason)
		case "users", "widgets":
			if !data.Complete {
				values["partial"] = e.Data
			} else {
				if e.Type == "users" {
					active := 0
					for _, u := range data.Items {
						if u.Active {
							active++
						}
					}
					var snapshot map[string]json.RawMessage
					if err = json.Unmarshal(e.Data, &snapshot); err != nil {
						return false, err
					}
					snapshot["active_count"], _ = json.Marshal(active)
					values["full"], _ = json.Marshal(snapshot)
				} else {
					values["full"] = e.Data
				}
			}
		default:
			values["full"] = e.Data
		}
		var fresh, recovered bool
		for slot, v := range values {
			success, diff, recovery, writeErr := putObservation(ctx, tx, id, pending, component, slot, v, e.ObservedAt, at, e.EventID)
			if writeErr != nil {
				return false, writeErr
			}
			fresh = fresh || success
			changed = changed || diff
			recovered = recovered || recovery
		}
		if !fresh {
			return false, nil
		}
		if recovered {
			kind = "recovered"
			changed = true
		}
		if pending != nil {
			changed = false
		}
	}
	if err != nil {
		return false, err
	}
	if changed {
		_, err = tx.Exec(ctx, `INSERT INTO platform_external.history(id,external_id,kind,component,observed_at,received_at) VALUES($1,$2,$3,NULLIF($4,''),$5,$6)`, e.EventID, id, kind, component, e.ObservedAt, at)
	}
	return true, err
}

// A partial list, failure and last full list occupy different slots. The ordering
// key is capped at receipt time, so a fast browser cannot freeze a component.
func putObservation(ctx context.Context, tx pgx.Tx, id uuid.UUID, pending *uuid.UUID, component, slot string, v json.RawMessage, observed, received time.Time, event uuid.UUID) (bool, bool, bool, error) {
	var changed, recovered bool
	err := tx.QueryRow(ctx, `WITH old AS MATERIALIZED (
 SELECT slot,value, (least(observed_at,received_at),received_at,event_id) >= (least($6::timestamptz,$7::timestamptz),$7,$8::uuid) AS newer
 FROM platform_external.observations WHERE external_id=$1 AND attempt_id IS NOT DISTINCT FROM $2::uuid AND component=$3
 ), applied AS (
 INSERT INTO platform_external.observations(external_id,attempt_id,component,slot,value,observed_at,received_at,event_id)
 SELECT $1,$2,$3,$4,$5::jsonb,$6,$7,$8
 WHERE NOT EXISTS(SELECT FROM old WHERE newer AND (slot=$4 OR
 ($4='partial' AND slot='full') OR ($4='error' AND slot<>'error') OR
 ($4='trial_end' AND $5::jsonb<>'null'::jsonb AND slot='pay_type' AND value #>> '{}' <> 'trial')))
 ON CONFLICT (external_id,attempt_id,component,slot) DO UPDATE SET value=excluded.value,
 observed_at=excluded.observed_at,received_at=excluded.received_at,event_id=excluded.event_id
 RETURNING slot
 ), cleared AS (
 DELETE FROM platform_external.observations WHERE external_id=$1 AND attempt_id IS NOT DISTINCT FROM $2 AND component=$3
 AND EXISTS(SELECT FROM applied) AND slot IN (
 SELECT slot FROM old WHERE NOT newer AND (
 (slot='error' AND $4 NOT IN ('error','partial')) OR (slot='partial' AND $4='full')
 ))
 RETURNING slot
 )
 SELECT NOT EXISTS(SELECT FROM old WHERE slot=$4 AND value=$5::jsonb),EXISTS(SELECT FROM cleared WHERE slot='error') FROM applied`,
		id, pending, component, slot, v, observed, received, event).Scan(&changed, &recovered)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, false, false, nil
	}
	return err == nil, changed, recovered, err
}

func publishPending(ctx context.Context, tx pgx.Tx, id, attempt uuid.UUID) error {
	type pendingSlot struct {
		Component, Slot    string
		Value              json.RawMessage
		Observed, Received time.Time
		Event              uuid.UUID
	}
	rows, err := tx.Query(ctx, `SELECT component,slot,value,observed_at,received_at,event_id FROM platform_external.observations WHERE external_id=$1 AND attempt_id=$2 ORDER BY observed_at,received_at,event_id`, id, attempt)
	if err != nil {
		return err
	}
	items, err := pgx.CollectRows(rows, pgx.RowToStructByPos[pendingSlot])
	if err != nil {
		return err
	}
	for _, s := range items {
		if _, _, _, err = putObservation(ctx, tx, id, nil, s.Component, s.Slot, s.Value, s.Observed, s.Received, s.Event); err != nil {
			return err
		}
	}
	if _, err = tx.Exec(ctx, `INSERT INTO platform_external.usage_days(external_id,day) SELECT external_id,day FROM platform_external.usage_days WHERE external_id=$1 AND attempt_id=$2 ON CONFLICT DO NOTHING`, id, attempt); err != nil {
		return err
	}
	return clearPending(ctx, tx, attempt)
}
func clearPending(ctx context.Context, tx pgx.Tx, attempt uuid.UUID) error {
	_, err := tx.Exec(ctx, `WITH cleaned AS (DELETE FROM platform_external.observations WHERE attempt_id=$1) DELETE FROM platform_external.usage_days WHERE attempt_id=$1`, attempt)
	return err
}
