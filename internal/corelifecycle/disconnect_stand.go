//go:build rakurs_test_stand

package corelifecycle

import (
	"context"
	"errors"
	"os"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

const standOrigin = "https://test-admin.rkrs.ru"

func TestDisconnectEnabled() (bool, error) {
	switch os.Getenv("CORE_TEST_SINGLE_INSTALLATION_DISCONNECT_CONFIRM") {
	case "", "false":
		return false, nil
	case "true":
		if os.Getenv("PUBLIC_BASE_URL") == standOrigin {
			return true, nil
		}
	}
	return false, errors.New("invalid test stand disconnect configuration")
}

// Only private test pairs can use the exception. Confirm the denied refresh
// against both the locked credential and the immutable audit of the same epoch.
func allowTestDisconnect(ctx context.Context, tx pgx.Tx, i Installation, input *DisconnectConfirmation, obs WidgetObservation, replay bool) (bool, error) {
	if ok, err := TestDisconnectEnabled(); !ok || err != nil {
		return false, err
	}
	if i.Status != "reauth_required" {
		return false, nil
	}
	switch {
	case obs.Reason == "widget_row_absent" && obs.Source != uuid.Nil && !replay:
		input.Basis = "test_stand_single_installation_absent_check"
	case obs.Reason == "no_verification_source" && obs.Source == uuid.Nil:
		input.Basis = "test_stand_single_installation_auto"
	default:
		return false, nil
	}
	var category string
	err := tx.QueryRow(ctx, `SELECT oc.last_failure_category FROM installations i
 JOIN integrations g ON g.id=i.integration_id
 JOIN platform_lifecycle_integrations m ON m.integration_id=g.id AND m.product_code=g.code
 JOIN oauth_credentials oc ON oc.installation_id=i.id
 WHERE i.id=$1 AND i.account_domain IN ('amotehrkrs.amocrm.ru','demorkrs.amocrm.ru')
 AND g.redirect_uri=$2 AND g.code IN ('rkrs_compact_fields','rkrs_client_avatar','rkrs_dynamic_fields')
 AND oc.last_failure_at>=$3 AND oc.last_failure_operation='refresh'
 AND oc.last_failure_token_version=oc.token_version
 AND ((oc.last_failure_category='invalid_grant' AND oc.last_failure_status IN (400,401))
  OR (oc.last_failure_category='ambiguous_unauthorized' AND oc.last_failure_status=401))
 AND EXISTS(SELECT FROM audit_log a WHERE a.installation_id=i.id AND a.actor_type='oauth'
 AND a.action IN ('oauth.refresh_rejected','oauth.refresh_failed') AND a.created_at=oc.last_failure_at
 AND a.metadata->>'category'=oc.last_failure_category AND a.metadata->>'operation'='refresh'
 AND (a.metadata->>'status_code')::int=oc.last_failure_status
 AND (a.metadata->>'token_version')::bigint=oc.token_version)
 AND NOT EXISTS(SELECT FROM platform_lifecycle_diagnostic_ledger d WHERE d.installation_id=i.id
  AND d.created_at>=$3 AND d.kind IN ('disconnect_access_retained','disconnect_oauth_revoked','disconnect_superseded'))
 AND ($4 OR NOT EXISTS(SELECT FROM installations src JOIN integrations sg ON sg.id=src.integration_id
 JOIN oauth_credentials sc ON sc.installation_id=src.id
 WHERE src.account_id=i.account_id AND src.id<>i.id AND src.status='active' AND sg.status='active'
 AND sc.expires_at>now() AND NOT sc.refresh_uncertain))
 AND (NOT $5 OR EXISTS(SELECT FROM platform_lifecycle_diagnostic_ledger d
  WHERE d.installation_id=i.id AND d.check_id=$6 AND d.kind='disconnect_review'
  AND d.reason='no_verification_source_'||oc.last_failure_category))
 FOR UPDATE OF oc`, i.ID, standOrigin+"/oauth/amocrm/callback", input.ReceivedAt, obs.Source != uuid.Nil, replay, input.Evidence).Scan(&category)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if obs.Source == uuid.Nil {
		input.Reason += "_" + category
	}
	return true, nil
}
