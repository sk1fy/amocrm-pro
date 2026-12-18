package corelifecycle

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sk1fy/amocrm-pro/internal/jobs"
	wire "github.com/sk1fy/amocrm-pro/internal/platformlifecycle"
)

// WidgetObservation is emitted by the worker only after reading the widget list
// with another credential of this same tenant or finding no eligible source.
type WidgetObservation struct {
	TargetVersion int64
	Reason        string
	Source        uuid.UUID
	SourceVersion int64
}

func (s *Store) ConfirmWidgetCheck(ctx context.Context, job jobs.Job, observation WidgetObservation) (bool, error) {
	if job.InstallationID == nil || job.ID == uuid.Nil || job.Attempts < 1 {
		return false, nil
	}
	return s.verifyDisconnect(ctx, *job.InstallationID, job.ID, job.Attempts, observation, true)
}

// RetryTestDisconnect is restricted to a completed, audited no-source review.
// An absent list row cannot be replayed: it would require another fresh read.
func (s *Store) RetryTestDisconnect(ctx context.Context, id, check uuid.UUID, apply bool) (bool, error) {
	if ok, err := TestDisconnectEnabled(); !ok || err != nil {
		return false, err
	}
	return s.verifyDisconnect(ctx, id, check, 0, WidgetObservation{Reason: "no_verification_source"}, apply)
}

func (s *Store) verifyDisconnect(ctx context.Context, id, check uuid.UUID, attempt int, obs WidgetObservation, apply bool) (bool, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	i, err := LockInstallation(ctx, tx, id)
	if err != nil {
		return false, err
	}
	if i.IntegrationStatus != "active" || (i.Status != "active" && i.Status != "reauth_required") {
		return false, nil
	}

	// A delivery can be duplicated or delayed. Re-read the durable hook and
	// ensure this is the same worker attempt after the external verification.
	var payload []byte
	err = tx.QueryRow(ctx, `SELECT payload FROM jobs WHERE installation_id=$1 AND id=$2 AND type='oauth.disconnect'
 AND ((status='processing' AND attempts=$3 AND $3>0 AND locked_until>clock_timestamp())
 OR ($3=0 AND status='completed' AND result->>'outcome'='review')) FOR UPDATE`, id, check, attempt).Scan(&payload)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var signal disconnectSignalPayload
	if err = json.Unmarshal(payload, &signal); err != nil {
		return false, err
	}
	if signal.HookReason != wire.HookReasonIntegrationUninstalled || signal.Sequence < 1 || signal.Generation < 1 || signal.AuthorizationSequence < 1 || signal.TokenVersion < 1 || signal.ReceivedAt.IsZero() {
		return false, nil
	}
	targetVersion := signal.TokenVersion
	if attempt > 0 && obs.TargetVersion != targetVersion {
		// A newer token is acceptable only if this exact job changed it.
		if obs.Reason != "active_false" || obs.TargetVersion != targetVersion+1 {
			return false, nil
		}
		var rotated bool
		err = tx.QueryRow(ctx, `SELECT EXISTS (SELECT FROM audit_log WHERE installation_id=$1
   AND actor_type='worker' AND action='disconnect.refresh_rotated'
   AND metadata->>'check_id'=$2::uuid::text AND (metadata->>'previous_version')::bigint=$3
   AND (metadata->>'token_version')::bigint=$4)`, id, check, targetVersion, obs.TargetVersion).Scan(&rotated)
		if err != nil || !rotated {
			return false, err
		}
		targetVersion = obs.TargetVersion
	}
	var ok bool
	err = tx.QueryRow(ctx, `SELECT EXISTS (
 SELECT FROM platform_lifecycle_cursors c JOIN oauth_credentials oc USING(installation_id)
 JOIN platform_lifecycle_scope sc ON sc.account_id=$3 AND sc.integration_id=$4
 JOIN platform_lifecycle_diagnostic_ledger d USING(installation_id)
 WHERE c.installation_id=$1 AND d.check_id=$2 AND d.kind='disconnect_received'
 AND c.generation=$5 AND NOT c.closed AND oc.token_version=$10
 AND (oc.lease_token IS NULL OR oc.lease_until<=now())
 AND ((c.sequence=$7 AND c.authorization_sequence=$8)
 OR (c.sequence=$7+1 AND c.authorization_sequence=c.sequence AND EXISTS (
  SELECT FROM platform_lifecycle_ledger l WHERE l.installation_id=$1 AND l.sequence=c.sequence
   AND l.reason IN ('refresh_ambiguous_unauthorized','refresh_definitively_rejected'))))
 AND EXISTS (SELECT FROM audit_log a WHERE a.installation_id=$1 AND a.action='disconnect.received'
   AND a.metadata->>'check_id'=$2::uuid::text AND a.metadata->>'hook_reason'='integration_uninstalled'
   AND (a.metadata->>'received_at')::timestamptz=$9
   AND (a.metadata->>'token_version')::bigint=$6 AND (a.metadata->>'sequence')::bigint=$7)
 AND NOT EXISTS(SELECT FROM audit_log a WHERE a.installation_id=$1 AND a.action='disconnect.received'
  AND (a.metadata->>'received_at')::timestamptz>=$9
  AND (a.metadata->>'check_id' IS DISTINCT FROM $2::uuid::text OR a.metadata->>'hook_reason' IS DISTINCT FROM 'integration_uninstalled'))
 )`, id, check, i.Account, i.Integration, signal.Generation, signal.TokenVersion, signal.Sequence, signal.AuthorizationSequence, signal.ReceivedAt, targetVersion).Scan(&ok)
	if err != nil || !ok {
		return false, err
	}

	if obs.Source != uuid.Nil {
		err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM installations src JOIN integrations g ON g.id=src.integration_id
  JOIN oauth_credentials oc ON oc.installation_id=src.id
  JOIN platform_lifecycle_scope sc ON sc.integration_id=g.id AND sc.account_id=src.account_id
  JOIN platform_lifecycle_cursors cur ON cur.installation_id=src.id AND NOT cur.closed
  WHERE src.id=$1 AND src.account_id=$2 AND g.id<>$3 AND src.status='active' AND g.status='active'
   AND oc.expires_at>clock_timestamp() AND NOT oc.refresh_uncertain AND oc.token_version=$4)`, obs.Source, i.Account, i.Integration, obs.SourceVersion).Scan(&ok)
		if err != nil || !ok {
			return false, err
		}
	}
	input := DisconnectConfirmation{Sequence: signal.Sequence, Generation: signal.Generation, TokenVersion: targetVersion,
		Evidence: check, ReceivedAt: signal.ReceivedAt, HookReason: signal.HookReason, ConfirmedAt: time.Now().UTC(),
		Basis: "independent_widget_check", Reason: obs.Reason}
	if obs.Reason != "active_false" || obs.Source == uuid.Nil {
		ok, err = allowTestDisconnect(ctx, tx, i, &input, obs, attempt == 0)
		if err != nil || !ok {
			return false, err
		}
	}
	if !apply {
		return true, nil
	}
	return s.confirmDisconnectTx(ctx, tx, i, input, input.Sequence, input.TokenVersion, check)
}
