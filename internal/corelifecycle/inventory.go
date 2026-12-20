package corelifecycle

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/prometheus/client_golang/prometheus"
	wire "github.com/sk1fy/amocrm-pro/internal/platformlifecycle"
)

// Missing ownership is not evidence of an installation. Report it, never
// synthesize a grant, contact or journal position from an observation.
func (s *Store) MonitorInventory(ctx context.Context, c *CatalogClient, reg prometheus.Registerer, logger *slog.Logger) {
	missing := prometheus.NewGauge(prometheus.GaugeOpts{Name: "amocrm_widget_platform_only", Help: "Platform widget bindings with no Core installation at the last complete scan."})
	completed := prometheus.NewGauge(prometheus.GaugeOpts{Name: "amocrm_widget_inventory_last_success_seconds", Help: "Last complete Core/Platform inventory scan."})
	reg.MustRegister(missing, completed)
	go func() {
		t := time.NewTicker(5 * time.Minute)
		defer t.Stop()
		for ctx.Err() == nil {
			pass, cancel := context.WithTimeout(ctx, time.Minute)
			count, err := s.inventory(pass, c, logger)
			cancel()
			if err == nil {
				missing.Set(float64(count))
				completed.SetToCurrentTime()
			} else if ctx.Err() == nil {
				logger.Warn("widget inventory incomplete")
			}
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
		}
	}()
}

func (s *Store) inventory(ctx context.Context, c *CatalogClient, logger *slog.Logger) (int, error) {
	u, err := url.Parse(c.endpoint)
	if err != nil {
		return 0, err
	}
	u.Path = wire.InventoryPath
	count := 0
	after := uuid.Nil
	for {
		u.RawQuery = "after=" + after.String()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
		if err != nil {
			return 0, err
		}
		res, err := c.http.Do(req)
		if err != nil {
			return 0, err
		}
		raw, err := io.ReadAll(io.LimitReader(res.Body, wire.MaxBody+1))
		res.Body.Close()
		var ids []uuid.UUID
		if err != nil || res.StatusCode != 200 || wire.Decode(raw, &ids) != nil || len(ids) > wire.InventoryBatch || ids == nil {
			return 0, errors.New("invalid inventory response")
		}
		for _, id := range ids {
			if bytes.Compare(id[:], after[:]) <= 0 {
				return 0, errors.New("invalid inventory order")
			}
			after = id
		}
		if len(ids) == 0 {
			return count, nil
		}
		rows, err := s.pool.Query(ctx, `SELECT x.id FROM unnest($1::uuid[]) x(id) WHERE NOT EXISTS (SELECT FROM installations a WHERE a.id=x.id)`, ids)
		if err != nil {
			return 0, err
		}
		absent, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
		if err != nil {
			return 0, err
		}
		for _, id := range absent {
			count++
			logger.Warn("widget inventory mismatch", "reason_code", "platform_only", "installation_id", id)
		}
		if len(ids) < wire.InventoryBatch {
			return count, nil
		}
	}
}
