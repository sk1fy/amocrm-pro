package oauth

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/sk1fy/amocrm-pro/internal/integration/amocrm"
	wire "github.com/sk1fy/amocrm-pro/internal/platformlifecycle"
)

var errLegacyConflict = errors.New("legacy account and domain conflict")

func (s *Store) SetLegacyCheck(check func(context.Context, wire.LegacyCheck) (bool, error)) {
	s.legacyCheck = check
}

// LegacyGrant comes exclusively from the operator's trusted, stopped OAuth
// writer. Browser traffic is never a source of credentials or consent.
type LegacyGrant struct {
	Code      string    `json:"code"`
	Domain    string    `json:"domain"`
	AccountID int64     `json:"account_id"`
	ClientID  string    `json:"client_id"`
	Access    string    `json:"access_token"`
	Refresh   string    `json:"refresh_token"`
	Expires   time.Time `json:"expires_at"`
}

type legacyVerifier interface {
	WidgetVerifier
	GetAccount(context.Context, string, string) (Account, error)
}

// RecoverLegacy runs offline. Inventory can match a domain across all three widgets. Existing
// installations, including disabled and uninstalled ones, are never replaced.
func (s *Store) RecoverLegacy(ctx context.Context, v legacyVerifier, g LegacyGrant, apply bool) (string, error) {
	if !wire.ValidOAuthAccountDomain(g.Domain) {
		return "invalid", nil
	}
	if !apply && g.Code == "" {
		var known bool
		err := s.pool.QueryRow(ctx, `SELECT EXISTS(SELECT FROM installations a JOIN integrations i ON a.integration_id=i.id
 WHERE lower(a.account_domain)=$1 AND i.code IN ('rkrs_compact_fields','rkrs_dynamic_fields','rkrs_client_avatar'))`, g.Domain).Scan(&known)
		if err != nil {
			return "lookup_failed", err
		}
		if known {
			return "existing", nil
		}
		return "missing", nil
	}
	switch g.Code {
	case "rkrs_compact_fields", "rkrs_dynamic_fields", "rkrs_client_avatar":
	default:
		return "invalid", nil
	}
	i, err := s.FindIntegrationByCode(ctx, g.Code)
	if err != nil {
		return "integration_unavailable", err
	}
	var matches, conflicts, pending bool
	err = s.pool.QueryRow(ctx, `SELECT count(*)>0,
 count(*) FILTER(WHERE ($2>0 AND account_id<>$2) OR lower(account_domain)<>$3)>0,
 count(*) FILTER(WHERE status='pending')>0
 FROM installations WHERE integration_id=$1 AND (account_id=$2::bigint OR lower(account_domain)=$3)`, i.ID, g.AccountID, g.Domain).Scan(&matches, &conflicts, &pending)
	if err != nil {
		return "lookup_failed", err
	}
	if conflicts {
		return "identity_conflict", errLegacyConflict
	}
	if pending {
		return "pending", nil
	}
	if matches {
		return "existing", nil
	}
	if !apply {
		return "missing", nil
	}
	if g.AccountID <= 0 || i.ClientID != g.ClientID || g.Access == "" || g.Refresh == "" || !g.Expires.After(time.Now().Add(time.Minute)) {
		return "needs_oauth", nil
	}
	if s.installPolicy == nil {
		return "policy_unavailable", errors.New("missing catalog")
	}
	a, err := v.GetAccount(ctx, g.Domain, g.Access)
	if err != nil {
		return "account_unverified", err
	}
	if a.ID != g.AccountID || a.Subdomain != strings.SplitN(g.Domain, ".", 2)[0] {
		return "identity_mismatch", nil
	}
	check, err := v.CheckWidget(ctx, g.Domain, g.Access, i.ClientID)
	if err != nil || check.State != amocrm.WidgetStateActive {
		return "widget_unverified", err
	}
	if s.legacyCheck == nil {
		return "policy_unavailable", errors.New("legacy Platform check unavailable")
	}
	allowed, err := s.legacyCheck(ctx, wire.LegacyCheck{Integration: i.ID, Account: g.AccountID, Product: g.Code})
	if err != nil || !allowed {
		return "platform_conflict", err
	}
	now := time.Now().Unix()
	ttl := g.Expires.Unix() - now
	if ttl <= 60 || ttl > int64((1<<63-1)/time.Second) {
		return "needs_oauth", nil
	}
	_, err = s.saveInstallation(ctx, i, a, g.Domain, Token{AccessToken: g.Access, RefreshToken: g.Refresh, ServerTime: now, ExpiresIn: ttl}, reauthorizationScope{legacyInsert: true}, "")
	if errors.Is(err, errLegacyConflict) {
		return "identity_conflict", err
	}
	if err != nil {
		return "save_failed", err
	}
	return "staged", nil
}
