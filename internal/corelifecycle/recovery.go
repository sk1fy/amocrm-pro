package corelifecycle

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	wire "github.com/sk1fy/amocrm-pro/internal/platformlifecycle"
)

const recoveryResource = "platform_widget_recovery"
const LegacyImportReason = "legacy_import"

func (c *CatalogClient) CheckLegacy(ctx context.Context, q wire.LegacyCheck) (bool, error) {
	u, err := url.Parse(c.endpoint)
	if err != nil {
		return false, err
	}
	u.Path = wire.LegacyCheckPath
	raw, err := json.Marshal(q)
	if err != nil {
		return false, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u.String(), bytes.NewReader(raw))
	if err != nil {
		return false, err
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := c.http.Do(req)
	if err != nil {
		return false, err
	}
	defer res.Body.Close()
	var decision wire.LegacyDecision
	body, err := io.ReadAll(io.LimitReader(res.Body, wire.MaxBody+1))
	if err != nil || res.StatusCode != 200 || wire.Decode(body, &decision) != nil {
		return false, errors.New("legacy preflight unavailable")
	}
	return decision.Allowed, nil
}

// An accepted inbox receipt is insufficient. Only an exact applied event
// can release the original pending installation and schedule its webhook.
func (s *Store) finishLegacy(ctx context.Context, id, event uuid.UUID, product string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	inst, err := LockInstallation(ctx, tx, id)
	if err != nil {
		return err
	}
	if inst.Status != "pending" {
		return nil
	} // a fresh OAuth or an operator won
	if inst.IntegrationStatus != "active" {
		return ErrAccessProofDenied
	}
	tag, err := tx.Exec(ctx, `UPDATE installations a SET status='active',updated_at=now()
 FROM platform_lifecycle_cursors c JOIN platform_lifecycle_ledger l ON l.installation_id=c.installation_id AND l.sequence=c.sequence
 JOIN oauth_credentials oc ON oc.installation_id=c.installation_id
 WHERE a.id=$1 AND a.id=c.installation_id AND l.event_id=$2 AND l.reason='legacy_import'
 AND c.sequence=1 AND NOT c.closed AND oc.token_version=1 AND oc.expires_at>now()
 AND EXISTS(SELECT FROM platform_lifecycle_integrations m JOIN integrations i ON m.integration_id=i.id
 WHERE i.id=a.integration_id AND m.product_code=$3 AND i.code=$3 AND m.auto_enroll)
 AND NOT EXISTS(SELECT FROM installations other WHERE other.id<>a.id AND other.integration_id=a.integration_id AND lower(other.account_domain)=lower(a.account_domain))`, id, event, product)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return ErrAccessProofDenied
	}
	if _, err = tx.Exec(ctx, `INSERT INTO jobs(installation_id,type,priority,payload) VALUES($1,'webhook.reconcile',10,jsonb_build_object('installation_id',$1::uuid))`, id); err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, `INSERT INTO audit_log(installation_id,actor_type,action,object_type,object_id,metadata)
 VALUES($1,'worker','oauth.legacy_import','installation',$1::uuid::text,jsonb_build_object('event_id',$2::uuid))`, id, event); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (s *Store) guardedEvent(ctx context.Context, id, event uuid.UUID) (raw []byte, product string, legacy bool, err error) {
	err = s.pool.QueryRow(ctx, `SELECT CASE WHEN l.reason='legacy_import' AND c.sequence>l.sequence AND EXISTS(SELECT FROM platform_lifecycle_deliveries d WHERE d.event_id=l.event_id)
 THEN NULL ELSE l.body END,m.product_code,l.reason='legacy_import'
 FROM platform_lifecycle_ledger l JOIN installations a ON a.id=l.installation_id
 JOIN platform_lifecycle_integrations m ON m.integration_id=a.integration_id
 JOIN platform_lifecycle_scope sc ON sc.integration_id=a.integration_id AND sc.account_id=a.account_id
 JOIN platform_lifecycle_cursors c ON c.installation_id=a.id
 WHERE l.event_id=$1 AND l.installation_id=$2 AND (c.sequence=l.sequence OR (l.reason='legacy_import' AND l.sequence=1 AND c.sequence>1))`, event, id).Scan(&raw, &product, &legacy)
	if errors.Is(err, pgx.ErrNoRows) {
		err = ErrAccessProofDenied
	}
	return
}
