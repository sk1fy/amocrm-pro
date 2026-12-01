package productplatform

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sk1fy/amocrm-pro/internal/companycrm"
	"github.com/sk1fy/amocrm-pro/internal/productplatform/queue"
)

// Frozen v35 publisher: exercise real old-worker transactions against v36,
// including generation/child inserts before their current pointer is published.
func publishCompanyObservationV35(ctx context.Context, tx pgx.Tx, p companyJobPayload, job uuid.UUID, o companyObservation) (queue.Outcome, error) {
	var active companyActivation
	err := tx.QueryRow(ctx, `SELECT scope_id,epoch FROM platform_company.source_control WHERE singleton FOR UPDATE`).Scan(&active.Scope, &active.Epoch)
	if err != nil {
		return queue.Outcome{}, err
	}
	if active != p.companyActivation {
		return queue.Outcome{FailureCode: "source_scope_changed"}, nil
	}
	var current, linked *uuid.UUID
	err = tx.QueryRow(ctx, `SELECT current_generation,current_job_id FROM platform_company.source_components WHERE scope_id=$1 AND component=$2 FOR UPDATE`, p.Scope, p.Component).Scan(&current, &linked)
	if err != nil {
		return queue.Outcome{}, err
	}
	if linked == nil || *linked != job {
		return queue.Outcome{FailureCode: "source_scope_changed"}, nil
	}
	outcome := queue.Outcome{}
	if o.code != "" {
		outcome.FailureCode = o.code
		outcome.Retry = true
		outcome.RetryAfter = 5 * time.Second
	}
	if o.retry != nil || o.code == "source_rate_limited" {
		if o.retry == nil {
			at := time.Now().Add(outcome.RetryAfter)
			o.retry = &at
		}
		outcome.RetryAfter = max(outcome.RetryAfter, time.Until(*o.retry))
		if _, err = tx.Exec(ctx, `UPDATE platform_company.source_control SET retry_not_before=GREATEST(retry_not_before,$1,statement_timestamp()+interval '5 seconds') WHERE singleton`, *o.retry); err != nil {
			return outcome, err
		}
	}
	if o.code == "" {
		var raw []byte
		if p.Component == companyClients {
			raw, _ = json.Marshal(o.clients)
		} else {
			raw, _ = json.Marshal(o.metadata)
		}
		hash := sha256.Sum256(raw)
		var existing uuid.UUID
		var existingHash []byte
		var latest *time.Time
		err = tx.QueryRow(ctx, `SELECT max(observed_at) FROM platform_company.generations WHERE scope_id=$1 AND component=$2`, p.Scope, p.Component).Scan(&latest)
		if err != nil {
			return outcome, err
		}
		if latest != nil && o.source.ObservedAt.Before(*latest) {
			return queue.Outcome{}, nil
		}
		err = tx.QueryRow(ctx, `SELECT id,content_hash FROM platform_company.generations WHERE scope_id=$1 AND component=$2 AND observed_at=$3`, p.Scope, p.Component, o.source.ObservedAt).Scan(&existing, &existingHash)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return outcome, err
		}
		if existing != uuid.Nil && string(existingHash) != string(hash[:]) {
			o.code = "source_inconsistent"
			outcome = queue.Outcome{FailureCode: o.code, Retry: true, RetryAfter: time.Minute}
		} else {
			generation := existing
			if generation == uuid.Nil {
				generation = uuid.New()
				var fields *string
				var employees *[]companycrm.WorkflowEmployee
				if o.metadata != nil {
					fields = &o.metadata.RequiredFieldsState
					employees = o.metadata.Employees
				}
				_, err = tx.Exec(ctx, `INSERT INTO platform_company.generations(id,scope_id,component,observed_at,fresh_until,source_state,content_hash,required_fields_state,employees) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9)`, generation, p.Scope, p.Component, o.source.ObservedAt, o.source.FreshUntil, o.source.State, hash[:], fields, employees)
				if err != nil {
					return outcome, err
				}
				if err = insertCompanyContent(ctx, tx, generation, p.Scope, o); err != nil {
					return outcome, err
				}
			}
			_, err = tx.Exec(ctx, `UPDATE platform_company.source_components SET current_generation=$3 WHERE scope_id=$1 AND component=$2`, p.Scope, p.Component, generation)
			if err != nil {
				return outcome, err
			}
		}
	}
	state := o.source.State
	if o.code != "" && state != "disabled" {
		state = "error"
	}
	if state == "" {
		state = "error"
	}
	reportedCode := o.code
	if reportedCode == "" {
		reportedCode = safeCompanySourceCode(o.source.ErrorCode)
	}
	_, err = tx.Exec(ctx, `UPDATE platform_company.source_components SET attempt_state=$3,attempt_at=clock_timestamp(),error_code=NULLIF($4,''),next_refresh=clock_timestamp()+interval '1 minute' WHERE scope_id=$1 AND component=$2`, p.Scope, p.Component, state, reportedCode)
	return outcome, err
}
