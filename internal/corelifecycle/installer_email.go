package corelifecycle

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sk1fy/amocrm-pro/internal/integration/amocrm"
	wire "github.com/sk1fy/amocrm-pro/internal/platformlifecycle"
)

const (
	installerEmailBatch    = 10
	installerEmailInterval = 10 * time.Second
)

type installerProfiles interface {
	InstallerEmail(context.Context, uuid.UUID, int64) (string, error)
}

type InstallerEmailSync struct {
	store    *Store
	profiles installerProfiles
	endpoint string
	client   *http.Client
}

func NewInstallerEmailSync(store *Store, profiles installerProfiles, origin, identity string) (*InstallerEmailSync, error) {
	endpoint, client, err := platformClient(origin, identity, wire.InstallerEmailPath)
	if err != nil {
		return nil, err
	}
	return &InstallerEmailSync{store: store, profiles: profiles, endpoint: endpoint.String(), client: client}, nil
}

func (s *InstallerEmailSync) Run(ctx context.Context, log *slog.Logger) {
	defer s.client.CloseIdleConnections()
	ticker := time.NewTicker(installerEmailInterval)
	defer ticker.Stop()
	for ctx.Err() == nil {
		if err := s.syncBatch(ctx); err != nil && ctx.Err() == nil {
			log.Warn("installer email synchronization needs retry")
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (s *InstallerEmailSync) syncBatch(ctx context.Context) error {
	query, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	rows, err := s.store.pool.Query(query, `
		WITH active AS MATERIALIZED (
			SELECT i.id,i.integration_id,i.account_id,c.generation,i.installed_by,i.created_at
			FROM installations i
			JOIN integrations g ON g.id=i.integration_id
			JOIN platform_lifecycle_integrations m ON m.integration_id=i.integration_id
			JOIN platform_lifecycle_cursors c ON c.installation_id=i.id
			WHERE i.status='active' AND g.status='active' AND NOT c.closed
			  AND m.product_code IN ('rkrs_compact_fields','rkrs_client_avatar','rkrs_dynamic_fields')
		), candidates AS (
			SELECT id,integration_id,account_id,generation,installed_by,created_at,true AS is_current
			FROM active
			UNION ALL
			SELECT i.id,i.integration_id,i.account_id,prior.generation,prior.installed_by,i.created_at,false
			FROM active i
			JOIN platform_lifecycle_ledger l ON l.installation_id=i.id AND i.generation>1
			CROSS JOIN LATERAL jsonb_to_record(convert_from(l.body,'UTF8')::jsonb)
				AS prior(kind text,generation bigint,installed_by bigint)
			WHERE l.reason IN ('oauth_insert','oauth_upsert')
			  AND prior.kind IN ('installed','reinstalled') AND prior.generation<i.generation
		), due AS (
			SELECT p.id,p.integration_id,p.account_id,p.generation,p.installed_by
			FROM candidates p
			LEFT JOIN platform_installer_email_sync s ON s.installation_id=p.id AND s.generation=p.generation
			WHERE p.installed_by IS NOT NULL
			  AND (s.installation_id IS NULL OR (NOT s.delivered AND s.retry_at<=now()))
			ORDER BY s.retry_at NULLS FIRST,p.is_current DESC,p.created_at DESC,p.id,p.generation
			LIMIT $1
		), claimed AS (
			INSERT INTO platform_installer_email_sync AS sync (installation_id,generation,retry_at)
			SELECT id,generation,now()+interval '5 minutes' FROM due ORDER BY id,generation
			ON CONFLICT (installation_id,generation) DO UPDATE SET retry_at=EXCLUDED.retry_at
			WHERE NOT sync.delivered AND sync.retry_at<=now()
			RETURNING installation_id,generation
		)
		SELECT d.id,d.integration_id,d.account_id,d.generation,d.installed_by
		FROM due d JOIN claimed c ON c.installation_id=d.id AND c.generation=d.generation`, installerEmailBatch)
	if err != nil {
		return err
	}
	requests, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (input wire.InstallerEmail, err error) {
		err = row.Scan(&input.Installation, &input.Integration, &input.Account, &input.Generation, &input.User)
		return
	})
	if err != nil {
		return err
	}
	var result error
	for _, request := range requests {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		result = errors.Join(result, s.syncOne(ctx, request))
	}
	return result
}

func (s *InstallerEmailSync) syncOne(ctx context.Context, input wire.InstallerEmail) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	email, err := s.profiles.InstallerEmail(ctx, input.Installation, input.User)
	var apiError *amocrm.APIError
	if errors.Is(err, amocrm.ErrIncompleteResponse) ||
		(errors.As(err, &apiError) && (apiError.StatusCode == http.StatusForbidden || apiError.StatusCode == http.StatusNotFound)) ||
		(err == nil && !wire.ValidInstallerEmail(email)) {
		return s.finish(ctx, input, false)
	}
	if err != nil {
		return err
	}

	input.Email = email
	body, err := json.Marshal(input)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.endpoint, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	response, err := s.client.Do(req)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusNoContent {
		return errors.New("Platform installer email delivery failed")
	}
	return s.finish(ctx, input, true)
}

func (s *InstallerEmailSync) finish(ctx context.Context, input wire.InstallerEmail, delivered bool) error {
	_, err := s.store.pool.Exec(ctx, `
		UPDATE platform_installer_email_sync
		SET delivered=$3,retry_at=now()+interval '1 day'
		WHERE installation_id=$1 AND generation=$2 AND NOT delivered`, input.Installation, input.Generation, delivered)
	return err
}
