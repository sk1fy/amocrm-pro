package productplatform

import (
	"context"
	"crypto/sha256"
	"io"
	"mime"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sk1fy/amocrm-pro/internal/serviceapi"
)

const pipelineReportDeleteKind = "pipeline_report.delete"
const pipelineReportDeleteGrant = "clients.reports.delete"
const savedPipelinePageSize = 25

type savedPipelineReport struct {
	From       string    `json:"from"`
	To         string    `json:"to"`
	ObservedAt time.Time `json:"observed_at"`
	Revision   uuid.UUID `json:"revision"`
}

func (m managerHTTP) savedPipelineReports(w http.ResponseWriter, r *http.Request, env managerEnvelope) {
	account, idErr := managerUUID(r.PathValue("id"))
	query, err := boundedAccountQuery(r.URL.RawQuery)
	if idErr != nil || err != nil || len(query) > 1 || (len(query) == 1 && len(query["cursor"]) != 1) || (query.Has("cursor") && query.Get("cursor") == "") {
		writeManagerError(w, http.StatusBadRequest, "validation_failed", env.RequestID, 0)
		return
	}
	hash := sha256.Sum256([]byte("pipeline-reports:" + account.String()))
	ctx := r.Context()
	at, err := m.store.accountVisibleAt(ctx, account)
	if err != nil {
		writeManagerStoreError(w, env.RequestID, err)
		return
	}
	seek := licenseHistorySeek{snapshot: at}
	if cursor := query.Get("cursor"); cursor != "" {
		seek, err = m.options.parseLicenseHistoryCursor(cursor, env.Actor, hash)
		if err != nil {
			writeManagerStoreError(w, env.RequestID, err)
			return
		}
	}
	var after *time.Time
	if seek.id != uuid.Nil {
		after = &seek.recorded
	}
	rows, err := m.store.pool.Query(ctx, `
		SELECT period_from::text, period_to::text, observed_at, published_job_id
		FROM platform_manager.account_pipeline_reports r
		JOIN platform_manager.visible_accounts a ON a.account_id=r.account_id
		WHERE r.account_id=$1 AND r.report IS NOT NULL AND observed_at<=$2
		  AND ($3::timestamptz IS NULL OR (observed_at,published_job_id)<($3,$4))
		ORDER BY observed_at DESC,published_job_id DESC LIMIT $5`, account, seek.snapshot, after, seek.id, savedPipelinePageSize+1)
	if err != nil {
		writeManagerStoreError(w, env.RequestID, err)
		return
	}
	items, err := pgx.CollectRows(rows, pgx.RowToStructByPos[savedPipelineReport])
	if err != nil {
		writeManagerStoreError(w, env.RequestID, err)
		return
	}
	page := struct {
		Items []savedPipelineReport `json:"items"`
		Next  string                `json:"next_cursor,omitempty"`
	}{Items: items}
	if page.Items == nil {
		page.Items = []savedPipelineReport{}
	}
	if len(items) > savedPipelinePageSize {
		page.Items = items[:savedPipelinePageSize]
		last := page.Items[savedPipelinePageSize-1]
		page.Next = m.options.licenseHistoryCursor(licenseHistorySeek{
			snapshot: seek.snapshot, recorded: last.ObservedAt, id: last.Revision,
		}, env.Actor, hash)
	}
	writeLifecycleJSON(w, http.StatusOK, page)
}

func (m managerHTTP) deleteSavedPipelineReport(w http.ResponseWriter, r *http.Request, env managerEnvelope) {
	if !env.Actor.Grants["clients.read"] {
		writeManagerError(w, http.StatusForbidden, "permission_denied", env.RequestID, 0)
		return
	}
	cmd, commandErr := portraitCommand(r, env, pipelineReportDeleteKind, false)
	account, accountErr := managerUUID(r.PathValue("id"))
	cmd.Account = account
	media, _, _ := mime.ParseMediaType(singleManagerHeader(r.Header, "Content-Type"))
	raw, readErr := io.ReadAll(http.MaxBytesReader(w, r.Body, 1024))
	var item savedPipelineReport
	if commandErr != nil || accountErr != nil || media != "application/json" || readErr != nil ||
		readManagerObject(raw, map[string]any{"from": &item.From, "to": &item.To, "revision": &item.Revision, "observed_at": &item.ObservedAt}) != nil ||
		item.Revision == uuid.Nil || item.ObservedAt.IsZero() || !(serviceapi.PipelinePeriod{From: item.From, To: item.To}).Valid() {
		writeManagerError(w, http.StatusBadRequest, "validation_failed", env.RequestID, 0)
		return
	}
	out, err := m.store.mutate(r.Context(), cmd, item, func(ctx context.Context, tx pgx.Tx) (managerOutcome, error) {
		if err := lockRefreshSlot(ctx, tx, account, refreshPipelines); err != nil {
			return managerOutcome{}, err
		}
		tag, err := tx.Exec(ctx, `
			UPDATE platform_manager.account_pipeline_reports r
			SET observed_at=NULL,report=NULL
			WHERE account_id=$1 AND period_from=$2::text::date AND period_to=$3::text::date
			  AND report IS NOT NULL AND published_job_id=$4 AND observed_at=$5
			  AND NOT EXISTS(SELECT FROM platform_jobs.jobs j WHERE j.id=r.job_id AND j.status IN ('queued','running'))`,
			account, item.From, item.To, item.Revision, item.ObservedAt)
		if err != nil {
			return managerOutcome{}, err
		}
		if tag.RowsAffected() != 1 {
			return managerMutationResponse(http.StatusConflict, 0, managerProblem(http.StatusConflict, "version_conflict", cmd.RequestID, 0, 0))
		}
		_, err = tx.Exec(ctx, `
			INSERT INTO platform_manager.pipeline_report_deletions(command_id,actor_id,account_id,period_from,period_to,published_job_id)
			VALUES($1,$2,$3,$4::text::date,$5::text::date,$6)`, cmd.ID, cmd.Subject, account, item.From, item.To, item.Revision)
		if err != nil {
			return managerOutcome{}, err
		}
		return managerMutationResponse(http.StatusNoContent, 0, nil)
	})
	writePortraitOutcome(w, env.RequestID, out, err)
}
