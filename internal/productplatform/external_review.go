package productplatform

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

const externalReviewKind = "external_installation.review"

func (m managerHTTP) reviewExternal(w http.ResponseWriter, r *http.Request, env managerEnvelope) {
	if !m.externalAllowed(env.Actor) || !env.Actor.Grants["clients.read"] || !env.Actor.Grants["clients.write"] {
		writeManagerStoreError(w, env.RequestID, errManagerPermission)
		return
	}
	id, idErr := managerUUID(r.PathValue("id"))
	key, keyErr := managerUUID(singleManagerHeader(r.Header, "Idempotency-Key"))
	version, vErr := managerVersion(singleManagerHeader(r.Header, "If-Match"))
	ct, _, _ := mime.ParseMediaType(singleManagerHeader(r.Header, "Content-Type"))
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1024))
	var reviewed *bool
	if env.Command == uuid.Nil || idErr != nil || keyErr != nil || vErr != nil || ct != "application/json" || r.URL.RawQuery != "" || err != nil || readManagerObject(raw, map[string]any{"reviewed": &reviewed}) != nil || reviewed == nil {
		writeManagerError(w, 400, "validation_failed", env.RequestID, 0)
		return
	}
	outcome, err := m.externalReview(r.Context(), reviewCommand{ID: env.Command, Subject: env.Actor.Subject, Key: key, Episode: id, Version: version, RequestID: env.RequestID, Input: reviewInput{Reviewed: *reviewed}})
	if err != nil {
		writeManagerStoreError(w, env.RequestID, err)
		return
	}
	writeManagerOutcome(w, outcome)
}

func (m managerHTTP) externalReview(ctx context.Context, cmd reviewCommand) (managerOutcome, error) {
	var result managerOutcome
	tx, err := m.store.pool.Begin(ctx)
	if err != nil {
		return result, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	// Lock the same row as intake. Re-evaluate visibility and version after the lock.
	var id uuid.UUID
	if err = tx.QueryRow(ctx, `SELECT id FROM platform_external.accounts WHERE installation_id=$1 AND product_id=$2 FOR UPDATE`, cmd.Episode, m.options.External.Product).Scan(&id); err != nil {
		return result, accountReadError(err)
	}
	row, err := m.externalRow(ctx, tx, cmd.Episode, ` AND d.installation_id=$3`)
	if err != nil {
		return result, err
	}
	var match bool
	err = tx.QueryRow(ctx, `SELECT status,response,(subject_id=$1 AND idempotency_key=$2 AND installation_id=$3 AND expected_version=$4 AND reviewed=$5 AND id=$6)
 FROM platform_external.reviews WHERE (subject_id=$1 AND idempotency_key=$2) OR id=$6`,
		cmd.Subject, cmd.Key, cmd.Episode, cmd.Version, cmd.Input.Reviewed, cmd.ID).Scan(&result.status, &result.body, &match)
	if err == nil {
		if !match {
			return result, errManagerConflict
		}
		if result.status == 200 {
			var original externalInstallation
			if err = json.Unmarshal(result.body, &original); err != nil {
				return result, err
			}
			if original.Account != nil && (row.Account == nil || *original.Account != *row.Account) {
				return result, errManagerPermission
			}
			// Receipt contains no contact. Read it only while still visible to this subject.
			if original.Started != nil && row.Started != nil && original.Started.Equal(*row.Started) {
				original.Contact = row.Contact
			}
			return managerMutationResponse(200, original.Version, original)
		}
		return result, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return result, err
	}
	if row.Version != cmd.Version || row.Installed == nil {
		result, err = managerVersionConflict(managerCommand{RequestID: cmd.RequestID}, row.Version)
	} else {
		if row.Review.Reviewed != cmd.Input.Reviewed {
			kind := "returned"
			if cmd.Input.Reviewed {
				kind = "reviewed"
			}
			_, err = tx.Exec(ctx, `UPDATE platform_external.accounts SET reviewed_by=CASE WHEN $2 THEN $3::uuid END,
 reviewed_at=CASE WHEN $2 THEN statement_timestamp() END, version=version+1 WHERE id=$1`, id, cmd.Input.Reviewed, cmd.Subject)
			if err != nil {
				return result, err
			}
			_, err = tx.Exec(ctx, `INSERT INTO platform_external.history(id,external_id,kind,received_at,actor_id) VALUES($1,$2,$3,statement_timestamp(),$4)`, uuid.New(), id, kind, cmd.Subject)
			if err != nil {
				return result, err
			}
			row, err = m.externalRow(ctx, tx, cmd.Episode, ` AND d.installation_id=$3`)
			if err != nil {
				return result, err
			}
		}
		result, err = managerMutationResponse(200, row.Version, row)
	}
	if err != nil {
		return result, err
	}
	tag, err := tx.Exec(ctx, `INSERT INTO platform_external.reviews(id,subject_id,idempotency_key,installation_id,expected_version,reviewed,status,response)
 VALUES($1,$2,$3,$4,$5,$6,$7,CASE WHEN $7::integer=200 THEN ($8::jsonb-'contact') ELSE $8::jsonb END) ON CONFLICT DO NOTHING`,
		cmd.ID, cmd.Subject, cmd.Key, cmd.Episode, cmd.Version, cmd.Input.Reviewed, result.status, result.body)
	if err != nil {
		return result, err
	}
	if tag.RowsAffected() != 1 {
		return result, errManagerConflict
	}
	return result, tx.Commit(ctx)
}

func (m managerHTTP) externalReceipt(ctx context.Context, id uuid.UUID, actor managerActor) (managerReceipt, error) {
	var receipt managerReceipt
	err := m.store.pool.QueryRow(ctx, `SELECT r.id,CASE WHEN status=200 THEN 'completed' ELSE 'rejected' END FROM platform_external.reviews r
 JOIN platform_external.directory d USING (installation_id) WHERE r.id=$1 AND r.subject_id=$2 AND d.product_id=$3`, id, actor.Subject, m.options.External.Product).Scan(&receipt.ID, &receipt.State)
	if err != nil {
		return receipt, accountReadError(err)
	}
	if !actor.Grants["clients.read"] || !actor.Grants["clients.write"] {
		return receipt, errManagerPermission
	}
	receipt.Kind = externalReviewKind
	return receipt, nil
}
