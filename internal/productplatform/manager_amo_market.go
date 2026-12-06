package productplatform

import (
	"context"
	"encoding/json"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

const amoMarketSettingsCommandKind = "amo_market.settings"

type amoMarketSettings struct {
	Enabled bool  `json:"enabled"`
	Version int64 `json:"version"`
}

func readAmoMarketSettings(ctx context.Context, db accountScopeReader, lock string) (amoMarketSettings, error) {
	var result amoMarketSettings
	err := db.QueryRow(ctx, "SELECT enabled,version FROM platform_manager.amo_market_settings"+lock).
		Scan(&result.Enabled, &result.Version)
	return result, err
}

func (m managerHTTP) getAmoMarketSettings(w http.ResponseWriter, r *http.Request, env managerEnvelope) {
	if r.URL.RawQuery != "" {
		writeManagerError(w, http.StatusBadRequest, "validation_failed", env.RequestID, 0)
		return
	}
	current, err := readAmoMarketSettings(r.Context(), m.store.pool, "")
	if err != nil {
		writeManagerStoreError(w, env.RequestID, err)
		return
	}
	w.Header().Set("ETag", managerETag(current.Version))
	writeLifecycleJSON(w, http.StatusOK, current)
}

func (m managerHTTP) setAmoMarketSettings(w http.ResponseWriter, r *http.Request, env managerEnvelope) {
	cmd, commandErr := portraitCommand(r, env, amoMarketSettingsCommandKind, true)
	media, _, _ := mime.ParseMediaType(singleManagerHeader(r.Header, "Content-Type"))
	raw, readErr := io.ReadAll(http.MaxBytesReader(w, r.Body, 4096))
	var enabled *bool
	if commandErr != nil || r.URL.RawQuery != "" || media != "application/json" || readErr != nil ||
		readManagerObject(raw, map[string]any{"enabled": &enabled}) != nil || enabled == nil {
		writeManagerError(w, http.StatusBadRequest, "validation_failed", env.RequestID, 0)
		return
	}
	out, err := m.store.mutate(r.Context(), cmd, *enabled, func(ctx context.Context, tx pgx.Tx) (managerOutcome, error) {
		current, err := readAmoMarketSettings(ctx, tx, " FOR UPDATE")
		if err != nil {
			return managerOutcome{}, err
		}
		if current.Version != cmd.Version {
			return managerVersionConflict(cmd, current.Version)
		}
		if *enabled && m.options.AmoMarket == nil {
			return managerMutationResponse(http.StatusUnprocessableEntity, 0,
				managerProblem(http.StatusUnprocessableEntity, "business_rule_failed", cmd.RequestID, 0, 0))
		}
		if current.Enabled != *enabled {
			current.Enabled = *enabled
			err = tx.QueryRow(ctx, `UPDATE platform_manager.amo_market_settings SET enabled=$1,version=version+1 RETURNING version`,
				current.Enabled).Scan(&current.Version)
			if err != nil {
				return managerOutcome{}, err
			}
			_, err = tx.Exec(ctx, `INSERT INTO platform_manager.amo_market_settings_history(version,enabled,command_id,actor_id)
				VALUES($1,$2,$3,$4)`, current.Version, current.Enabled, cmd.ID, cmd.Subject)
			if err != nil {
				return managerOutcome{}, err
			}
		}
		return managerMutationResponse(http.StatusOK, current.Version, current)
	})
	writePortraitOutcome(w, env.RequestID, out, err)
}

// The private listener requires the Manager BFF mTLS identity before routing.
// This route is consumed only by the BFF background reader, with no user actor.
func (m managerHTTP) amoMarketSnapshots(w http.ResponseWriter, r *http.Request) {
	requestID := uuid.New()
	values, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil || len(values) != 1 || len(values["after"]) != 1 {
		writeManagerError(w, http.StatusBadRequest, "validation_failed", requestID, 0)
		return
	}
	after, err := strconv.ParseInt(values.Get("after"), 10, 64)
	if err != nil || after < 0 || strconv.FormatInt(after, 10) != values.Get("after") {
		writeManagerError(w, http.StatusBadRequest, "validation_failed", requestID, 0)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	rows, err := m.store.pool.Query(ctx, `SELECT snapshot FROM platform_manager.amo_market_outbox
		WHERE position > $1 ORDER BY position LIMIT 1`, after)
	if err != nil {
		writeManagerStoreError(w, requestID, err)
		return
	}
	snapshots, err := pgx.AppendRows(make([]json.RawMessage, 0, 1), rows, pgx.RowTo[json.RawMessage])
	if err != nil {
		writeManagerStoreError(w, requestID, err)
		return
	}
	writeLifecycleJSON(w, http.StatusOK, struct {
		Items []json.RawMessage `json:"items"`
	}{snapshots})
}
