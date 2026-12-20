package productplatform

import (
	"context"
	"errors"
	"io"
	"mime"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	wire "github.com/sk1fy/amocrm-pro/internal/platformlifecycle"
)

var errWidgetBlocked = errors.New("widget access denied")

var errActivationConflict = errors.New("activation contact changed")

func (s *LifecycleStore) activation(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	contentType, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if r.Method != http.MethodPost || contentType != "application/json" || r.URL.RawQuery != "" {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, wire.MaxBody))
	var input wire.ActivationRequest
	if err != nil || wire.Decode(raw, &input) != nil || !validActivation(input) {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 4*time.Second)
	defer cancel()
	result, err := s.storeActivation(ctx, input)
	if errors.Is(err, errWidgetBlocked) {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	if errors.Is(err, errActivationConflict) {
		w.WriteHeader(http.StatusConflict)
		return
	}
	if errors.Is(err, errInvalidPromo) {
		w.WriteHeader(http.StatusUnprocessableEntity)
		return
	}
	if errors.Is(err, pgx.ErrNoRows) {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	if err != nil {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	writeLifecycleJSON(w, http.StatusOK, result)
}

func validActivation(input wire.ActivationRequest) bool {
	p := input.Scope
	if p.Installation == uuid.Nil || p.Integration == uuid.Nil || p.Account <= 0 ||
		p.Generation <= 0 || p.AuthorizationSequence <= 0 {
		return false
	}
	if c := input.Contact; c != nil {
		phone, err := wire.ContactPhone(c.Phone)
		return err == nil && phone == c.Phone && c.UserID > 0 && c.Consent == wire.ContactConsent &&
			managerText(c.Name, 1, 512) && (c.Email == "" || managerText(c.Email, 1, 320)) &&
			(c.Role == "" || managerText(c.Role, 1, 256))
	}
	return true
}

// Point lookup equivalent to free_widget_access for a current, authorized
// episode. The bulk view materializes the entire installation directory.
// Only inventory at or ahead of the cursor may override its authorization.
const activationScopeSelect = `SELECT e.id,
        CASE WHEN p.code IN ('rkrs_compact_fields','rkrs_client_avatar') THEN
            COALESCE(p.line='FREE' AND p.catalog_version IS NOT NULL
                AND p.availability IN ('active','pilot')
                AND a.classification IS DISTINCT FROM 'Запрет работы'
                AND (i.installation_id IS NULL OR (i.current AND i.auth_state='authorized')), false)
        END`

const activationScopeFrom = `
		FROM platform_lifecycle.cursors c
		JOIN platform_lifecycle.episodes e ON e.installation_id=c.installation_id AND e.generation=c.generation
		JOIN platform_manager.account_memberships m ON m.installation_id=c.installation_id
		JOIN platform_lifecycle.products p ON p.id=m.product_id
        LEFT JOIN platform_manager.account_profiles a ON a.account_id=m.account_id
        LEFT JOIN platform_manager.core_inventory i ON i.installation_id=c.installation_id AND i.lifecycle_sequence>=c.sequence
		WHERE c.installation_id=$1 AND m.integration_id=$2 AND m.amo_account_id=$3
		  AND c.generation=$4 AND c.authorization_sequence=$5
		  AND c.effective_authorization='authorized' AND e.closed_at IS NULL`

const activationScopeSQL = activationScopeSelect + activationScopeFrom + " FOR UPDATE OF c"

// A single statement gives reads one consistent snapshot. A positive contact
// is immutable within its episode. Never cache eligibility or authorization.
func (s *LifecycleStore) readActivation(ctx context.Context, p wire.ActivationScope) (wire.ActivationResult, error) {
	cached := s.contacts.lookup(p)
	var id uuid.UUID
	var allowed *bool
	var active bool
	err := s.pool.QueryRow(ctx, activationScopeSelect+`, CASE WHEN e.id=$6 THEN true ELSE
 EXISTS(SELECT FROM platform_manager.installation_contacts k WHERE k.episode_id=e.id) END `+activationScopeFrom,
		p.Installation, p.Integration, p.Account, p.Generation, p.AuthorizationSequence, cached).Scan(&id, &allowed, &active)
	if err != nil {
		return wire.ActivationResult{}, err
	}
	if allowed != nil && !*allowed {
		return wire.ActivationResult{}, errWidgetBlocked
	}
	if active && cached != id {
		s.contacts.remember(p, id)
	}
	return wire.ActivationResult{Activated: active}, nil
}

func (s *LifecycleStore) storeActivation(ctx context.Context, input wire.ActivationRequest) (wire.ActivationResult, error) {
	var result wire.ActivationResult
	if input.Contact == nil {
		return s.readActivation(ctx, input.Scope)
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return result, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	p := input.Scope
	var episode uuid.UUID
	var eligible *bool
	err = tx.QueryRow(ctx, activationScopeSQL, p.Installation, p.Integration, p.Account, p.Generation, p.AuthorizationSequence).Scan(&episode, &eligible)
	if err != nil {
		return result, err
	}
	if eligible != nil && !*eligible {
		return result, errWidgetBlocked
	}
	c := input.Contact

	tag, err := tx.Exec(ctx, `
			INSERT INTO platform_manager.installation_contacts(episode_id,amo_user_id,name,email,role,phone,consent_version)
			VALUES($1,$2,$3,NULLIF($4,''),NULLIF($5,''),$6,$7) ON CONFLICT(episode_id) DO NOTHING`,
		episode, c.UserID, c.Name, c.Email, c.Role, c.Phone, c.Consent)
	if err != nil {
		return result, err
	}
	if tag.RowsAffected() == 0 {
		// Replays are idempotent only for the same user-submitted data.
		// Profile enrichment may change and is not part of the intent.
		var matched bool
		err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM platform_manager.installation_contacts
				WHERE episode_id=$1 AND amo_user_id=$2 AND name=$3 AND phone=$4 AND consent_version=$5)`,
			episode, c.UserID, c.Name, c.Phone, c.Consent).Scan(&matched)
		if err != nil {
			return result, err
		}
		if !matched {
			return result, errActivationConflict
		}
		if c.Promo != "" && normalizedPromo(c.Promo) == "" {
			return result, errInvalidPromo
		}
		var promoMatches bool
		err = tx.QueryRow(ctx, `SELECT COALESCE((SELECT code FROM platform_manager.partner_redemptions
				WHERE episode_id=$1),'')=$2`, episode, normalizedPromo(c.Promo)).Scan(&promoMatches)
		if err != nil {
			return result, err
		}
		if !promoMatches {
			return result, errInvalidPromo
		}
		result.Activated = true
		return result, tx.Commit(ctx)
	}
	// A valid promo extends the trial. Any rejection rolls back the
	// contact and grant together, keeping a later activation eligible.
	if err = grantActivationTrial(ctx, tx, episode); err != nil {
		return result, err
	}
	if c.Promo != "" {
		if err = redeemPromo(ctx, tx, episode, c.Promo); err != nil {
			return result, err
		}
		result.Activated = true
		return result, tx.Commit(ctx)
	}
	_, err = tx.Exec(ctx, `
			UPDATE platform_jobs.jobs SET available_at=statement_timestamp()
			WHERE id=$1 AND kind='installation.deal' AND status='queued' AND attempt=0
			  AND available_at>statement_timestamp()`, episode)
	if err != nil {
		return result, err
	}
	result.Activated = true
	return result, tx.Commit(ctx)
}
