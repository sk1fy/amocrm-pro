package productplatform

import (
	"context"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sk1fy/amocrm-pro/internal/productplatform/queue"
	"github.com/sk1fy/amocrm-pro/internal/serviceapi"
	"github.com/sk1fy/amocrm-pro/internal/servicerpc/platformpb"
)

var errPipelinePeriodBusy = errors.New("another pipeline report period is running")

type pipelineReportResponse struct {
	State      string                             `json:"state"`
	ObservedAt *time.Time                         `json:"observed_at,omitempty"`
	Value      *serviceapi.ObservedPipelineReport `json:"value,omitempty"`
}

func pipelinePeriodQuery(raw string) (serviceapi.PipelinePeriod, bool) {
	params, err := url.ParseQuery(raw)
	if err != nil || len(params) != 2 || len(params["from"]) != 1 || len(params["to"]) != 1 {
		return serviceapi.PipelinePeriod{}, false
	}
	period := serviceapi.PipelinePeriod{From: params.Get("from"), To: params.Get("to")}
	return period, period.Valid()
}

func (m managerHTTP) pipelineReport(w http.ResponseWriter, r *http.Request, env managerEnvelope) {
	account, err := managerUUID(r.PathValue("id"))
	period, valid := pipelinePeriodQuery(r.URL.RawQuery)
	if err != nil || !valid {
		writeManagerError(w, http.StatusBadRequest, "validation_failed", env.RequestID, 0)
		return
	}
	var result pipelineReportResponse
	var jobState *queue.Status
	err = m.store.pool.QueryRow(r.Context(), `
		SELECT r.observed_at, r.report, j.status
		FROM platform_manager.visible_accounts a
		LEFT JOIN platform_manager.account_pipeline_reports r
		    ON r.account_id=a.account_id AND r.period_from=$2::text::date AND r.period_to=$3::text::date
		LEFT JOIN platform_jobs.jobs j ON j.id=r.job_id
		WHERE a.account_id=$1`, account, period.From, period.To).Scan(&result.ObservedAt, &result.Value, &jobState)
	if err != nil {
		writeManagerStoreError(w, env.RequestID, accountReadError(err))
		return
	}
	switch {
	case result.Value == nil && jobState != nil && *jobState == queue.Dead:
		result.State = "unavailable"
	case result.Value == nil:
		result.State = "unknown"
	case jobState != nil && *jobState != queue.Succeeded:
		result.State = "stale"
	default:
		result.State = "fresh"
	}
	writeLifecycleJSON(w, http.StatusOK, result)
}

func (m managerHTTP) refreshPipelineReport(w http.ResponseWriter, r *http.Request, env managerEnvelope) {
	account, accountErr := managerUUID(r.PathValue("id"))
	key, keyErr := managerUUID(singleManagerHeader(r.Header, "Idempotency-Key"))
	media, _, _ := mime.ParseMediaType(singleManagerHeader(r.Header, "Content-Type"))
	if accountErr != nil || keyErr != nil || r.URL.RawQuery != "" || media != "application/json" || len(r.Header.Values("If-Match")) != 0 {
		writeManagerError(w, http.StatusBadRequest, "validation_failed", env.RequestID, 0)
		return
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1024))
	var period serviceapi.PipelinePeriod
	if err != nil || readManagerObject(raw, map[string]any{"from": &period.From, "to": &period.To}) != nil || !period.Valid() {
		writeManagerError(w, http.StatusBadRequest, "validation_failed", env.RequestID, 0)
		return
	}
	m.writeAccountRefresh(w, r, env, account, key, accountRefreshInput{
		Components: []accountComponent{refreshPipelines}, Reason: "manual_pipeline_report", PipelinePeriod: &period,
	})
}

// Use the account's single refresh slot to bound load. Managers requesting the
// same period join the in-flight operation; a different period can retry later.
func enqueuePipelineReport(ctx context.Context, tx pgx.Tx, account uuid.UUID, scope sourceScope, period serviceapi.PipelinePeriod) (uuid.UUID, error) {
	var from, to string
	var current uuid.UUID
	err := tx.QueryRow(ctx, `
		SELECT r.job_id,r.period_from::text,r.period_to::text
		FROM platform_manager.account_refresh_slots s
		JOIN platform_jobs.jobs j ON j.id=s.job_id
		JOIN platform_manager.account_pipeline_reports r ON r.job_id=j.id AND r.account_id=s.account_id
		WHERE s.account_id=$1 AND s.component='pipelines' AND j.status IN ('queued','running')`, account).Scan(&current, &from, &to)
	if err == nil {
		if period.From != from || period.To != to {
			return uuid.Nil, errPipelinePeriodBusy
		}
		return current, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return uuid.Nil, err
	}
	job, err := enqueueAccountRefresh(ctx, tx, account, refreshPipelines, scope, false)
	if err != nil {
		return uuid.Nil, err
	}
	_, err = tx.Exec(ctx, `
		INSERT INTO platform_manager.account_pipeline_reports(account_id,period_from,period_to,job_id)
		VALUES ($1,$2::text::date,$3::text::date,$4)
		ON CONFLICT(account_id,period_from,period_to) DO UPDATE SET job_id=EXCLUDED.job_id`, account, period.From, period.To, job)
	return job, err
}

func decodePipelineReport(report *platformpb.PipelineReport) *serviceapi.ObservedPipelineReport {
	if report == nil || len(report.GetPipelines()) > 50 || report.GetTimeZone() == "" || len(report.GetTimeZone()) > 128 || report.GetTimeZone() == "Local" {
		return nil
	}
	if _, err := time.LoadLocation(report.GetTimeZone()); err != nil {
		return nil
	}
	value := &serviceapi.ObservedPipelineReport{TimeZone: report.GetTimeZone(), Pipelines: make([]serviceapi.PipelineReportRow, 0, len(report.GetPipelines()))}
	seenPipelines := map[string]bool{}
	var totals serviceapi.PipelineMetrics
	for _, pipe := range report.GetPipelines() {
		id, err := strconv.ParseInt(pipe.GetId(), 10, 64)
		if err != nil || id <= 0 || seenPipelines[pipe.GetId()] || !managerText(pipe.GetName(), 1, 500) || len(pipe.GetStages()) > 100 {
			return nil
		}
		seenPipelines[pipe.GetId()] = true
		row := serviceapi.PipelineReportRow{ID: pipe.GetId(), Name: pipe.GetName(), Stages: make([]serviceapi.PipelineReportStage, 0, len(pipe.GetStages()))}
		seenStages := map[string]bool{}
		for _, stage := range pipe.GetStages() {
			id, err := strconv.ParseInt(stage.GetId(), 10, 64)
			kind := stage.GetKind()
			if err != nil || id <= 0 || seenStages[stage.GetId()] || !managerText(stage.GetName(), 1, 500) ||
				kind != "open" && kind != "won" && kind != "lost" || (id == 142) != (kind == "won") || (id == 143) != (kind == "lost") ||
				kind == "open" && (stage.GetClosedCount() != 0 || stage.GetClosedSum() != 0) ||
				!serviceapi.ValidCallReportTotal(stage.GetCreatedCount(), stage.GetCreatedSum()) ||
				!serviceapi.ValidCallReportTotal(stage.GetClosedCount(), stage.GetClosedSum()) ||
				stage.GetCreatedSum() > serviceapi.MaxCallReportTotal-totals.CreatedSum ||
				stage.GetClosedSum() > serviceapi.MaxCallReportTotal-totals.ClosedSum ||
				stage.GetCreatedCount() > serviceapi.MaxCallReportTotal-totals.CreatedCount ||
				stage.GetClosedCount() > serviceapi.MaxCallReportTotal-totals.ClosedCount {
				return nil
			}
			totals.CreatedCount += stage.GetCreatedCount()
			totals.CreatedSum += stage.GetCreatedSum()
			totals.ClosedCount += stage.GetClosedCount()
			totals.ClosedSum += stage.GetClosedSum()
			seenStages[stage.GetId()] = true
			row.Stages = append(row.Stages, serviceapi.PipelineReportStage{ID: stage.GetId(), Name: stage.GetName(), Kind: kind,
				PipelineMetrics: serviceapi.PipelineMetrics{CreatedCount: stage.GetCreatedCount(), CreatedSum: stage.GetCreatedSum(),
					ClosedCount: stage.GetClosedCount(), ClosedSum: stage.GetClosedSum()}})
		}
		value.Pipelines = append(value.Pipelines, row)
	}
	return value
}

func publishPipelineReport(ctx context.Context, tx pgx.Tx, p accountRefreshPayload, obs accountObservation) (queue.Outcome, error) {
	classification, err := lockAccountClassification(ctx, tx, p.Account)
	if err != nil {
		return queue.Outcome{}, err
	}
	if classification == "Запрет работы" {
		return queue.Outcome{FailureCode: "account_blocked"}, nil
	}
	tag, err := tx.Exec(ctx, `UPDATE platform_manager.account_pipeline_reports
		SET observed_at=$3,report=$4 WHERE account_id=$1 AND job_id=$2`, p.Account, p.JobID, obs.At, obs.PipelineReport)
	if err == nil && tag.RowsAffected() == 0 {
		return queue.Outcome{FailureCode: accountSourceChanged}, nil
	}
	return queue.Outcome{}, err
}
