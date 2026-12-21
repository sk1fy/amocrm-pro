package productplatform

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

type placeGrant struct {
	Places int       `json:"places"`
	Until  time.Time `json:"until"`
}

type promoRequest struct {
	Grants       []placeGrant
	Partner, Key uuid.UUID
	Phones       []string
	Name         *string
	Revision     time.Time
	Until        *time.Time
	Action, Code string
	Enabled      bool
}

var promoPattern = regexp.MustCompile(`^[A-Za-z0-9-]{3,20}$`)

func normalizedPromo(raw string) string {
	if !promoPattern.MatchString(raw) {
		return ""
	}
	code := strings.ToUpper(raw)
	compact := strings.ReplaceAll(code, "-", "")
	for _, reserved := range []string{"RKRS", "RAKURS", "ADMIN", "AMOCRM"} {
		if strings.Contains(compact, reserved) {
			return ""
		}
	}
	if compact == "" {
		return ""
	}
	return code
}

func parsePromoRequest(raw []byte) (promoRequest, error) {
	var p promoRequest
	var partner string
	fields := map[string]any{"place_grants": &p.Grants, "partner_name": &p.Name, "phones": &p.Phones, "partner_id": &partner, "revision": &p.Revision, "pro_until": &p.Until, "action": &p.Action, "code": &p.Code, "enabled": &p.Enabled}
	if readManagerObject(raw, fields) != nil || p.Revision.IsZero() || !validPartnerPhones(p.Phones) {
		return p, errManagerInput
	}
	for _, grant := range p.Grants {
		if p.Action != "sync" || (grant.Places != 3 && grant.Places != 5) || grant.Until.IsZero() {
			return p, errManagerInput
		}
	}
	if p.Name != nil {
		*p.Name = strings.TrimSpace(*p.Name)
		if p.Action != "sync" || !managerText(*p.Name, 1, 200) {
			return p, errManagerInput
		}
	}
	var err error
	p.Partner, err = managerUUID(partner)
	if err != nil {
		return p, errManagerInput
	}
	switch p.Action {
	case "read", "sync":
		if fields["code"] == nil || fields["enabled"] == nil {
			return p, errManagerInput
		}
	case "create", "toggle":
		p.Code = normalizedPromo(p.Code)
		if p.Code == "" || (p.Action == "toggle") != (fields["enabled"] == nil) {
			return p, errManagerInput
		}
	default:
		return p, errManagerInput
	}
	return p, nil
}

func (m managerHTTP) partnerPromos(w http.ResponseWriter, r *http.Request) {
	id, idErr := managerUUID(singleManagerHeader(r.Header, "X-Request-ID"))
	media, _, _ := mime.ParseMediaType(singleManagerHeader(r.Header, "Content-Type"))
	raw, readErr := io.ReadAll(http.MaxBytesReader(w, r.Body, 65536))
	p, err := parsePromoRequest(raw)
	if err == nil && (p.Action == "toggle" || p.Action == "create") {
		p.Key, err = managerUUID(singleManagerHeader(r.Header, "Idempotency-Key"))
	}
	if idErr != nil || readErr != nil || media != "application/json" || r.URL.RawQuery != "" || err != nil {
		writeManagerError(w, 400, "validation_failed", id, 0)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()
	var result json.RawMessage
	err = pgx.BeginFunc(ctx, m.store.pool, func(tx pgx.Tx) error {
		if err := syncPartnerPromo(ctx, tx, p); err != nil {
			return err
		}
		if p.Action != "read" {
			result = json.RawMessage(`{"promos":[],"clients":[]}`)
			return nil
		}
		return tx.QueryRow(ctx, `WITH owned AS (
  SELECT code,enabled,created_at FROM platform_manager.partner_promos WHERE partner_id=$1
 ), referrals AS (
  SELECT r.created_at,c.name,c.phone,a.amo_account_id::text AS account_id,
   coalesce(i.current_domain,'') AS domain,coalesce(w.display_name,w.code) AS widget,r.code,w.line AS tier,
   CASE WHEN c.phone=ANY($2) OR EXISTS (
     SELECT FROM platform_manager.partner_installation_owners claimed
     JOIN platform_manager.installation_contacts contact ON contact.episode_id=claimed.id
     WHERE claimed.partner_id=$1 AND claimed.account_id=r.account_id AND contact.phone=ANY($2)
   ) THEN 'both' ELSE 'promo' END AS source,r.account_id AS internal_id
  FROM owned o JOIN platform_manager.partner_redemptions r USING(code)
  JOIN platform_manager.installation_contacts c ON c.episode_id=r.episode_id
  JOIN platform_lifecycle.accounts a ON a.id=r.account_id
  JOIN platform_lifecycle.products w ON w.id=r.product_id
  LEFT JOIN platform_manager.account_identities i ON i.account_id=r.account_id
  LEFT JOIN platform_manager.account_profiles profile ON profile.account_id=r.account_id
  WHERE r.new_client AND profile.classification IS DISTINCT FROM 'Запрет работы'
 ), clients AS (
  SELECT created_at,name,phone,account_id,domain,widget,code,tier,source,internal_id FROM referrals
  UNION ALL
  (SELECT DISTINCT ON (d.account_id) c.activated_at,c.name,c.phone,d.amo_account_id::text,
   coalesce(i.current_domain,''),d.product_name,'',w.line,'phone',d.account_id
  FROM platform_manager.partner_installation_owners d
  JOIN platform_manager.installation_contacts c ON c.episode_id=d.id
  JOIN platform_manager.partner_plans plan ON plan.partner_id=d.partner_id AND c.phone=ANY(plan.phones)
  JOIN platform_lifecycle.products w ON w.id=d.product_id
  LEFT JOIN platform_manager.account_identities i ON i.account_id=d.account_id
  LEFT JOIN platform_manager.account_profiles profile ON profile.account_id=d.account_id
  WHERE d.partner_id=$1 AND profile.classification IS DISTINCT FROM 'Запрет работы'
  AND NOT EXISTS(SELECT FROM platform_manager.partner_redemptions r WHERE r.account_id=d.account_id AND r.new_client)
  AND NOT EXISTS(SELECT FROM platform_manager.partner_redemptions r WHERE r.episode_id=d.id)
  ORDER BY d.account_id,c.activated_at DESC,d.id)
 ), visible_clients AS (
 SELECT c.created_at,c.account_id,c.domain,c.widget,c.tier,c.source,
  policy.locked AS over_limit,CASE WHEN policy.locked THEN '' ELSE c.name END AS name,
  CASE WHEN policy.locked THEN '' ELSE c.phone END AS phone,
  CASE WHEN policy.locked THEN '' ELSE c.code END AS code
 FROM clients c LEFT JOIN platform_manager.partner_account_places place
  ON place.partner_id=$1 AND place.account_id=c.internal_id
 CROSS JOIN LATERAL (SELECT coalesce(place.position>place.capacity,true) AS locked) policy
 ), totals AS (
  SELECT r.code,count(DISTINCT r.account_id) AS accounts,count(*) FILTER(WHERE r.new_client) AS clients
  FROM owned o JOIN platform_manager.partner_redemptions r USING(code) GROUP BY r.code
 )
 SELECT jsonb_build_object('promos',coalesce((SELECT jsonb_agg(to_jsonb(o)||jsonb_build_object(
 'accounts',coalesce(t.accounts,0),'clients',coalesce(t.clients,0)) ORDER BY o.created_at,o.code)
 FROM owned o LEFT JOIN totals t USING(code)),'[]'::jsonb),
 'clients',coalesce((SELECT jsonb_agg(c ORDER BY c.created_at DESC,c.account_id) FROM visible_clients c),'[]'::jsonb))`, p.Partner, p.Phones).Scan(&result)
	})
	if errors.Is(err, errManagerInput) {
		writeManagerError(w, 422, "promo_unavailable", id, 0)
		return
	}
	if err != nil {
		writeManagerStoreError(w, id, err)
		return
	}
	writeLifecycleJSON(w, 200, result)
}

// Only the plan outbox can replace a registration. An overlapping phone
// during a transfer never enables a direct or referral fallback claim.
func syncPartnerPromo(ctx context.Context, tx pgx.Tx, p promoRequest) error {
	if p.Action == "sync" {
		if p.Grants == nil {
			p.Grants = []placeGrant{}
		}
		tag, err := tx.Exec(ctx, `INSERT INTO platform_manager.partner_plans AS plan(partner_id,revision,pro_until,phones,partner_name,place_grants)
 VALUES($1,$2,$3,$4,$5,$6) ON CONFLICT(partner_id) DO UPDATE SET revision=excluded.revision,place_grants=excluded.place_grants,pro_until=excluded.pro_until,phones=excluded.phones,
 partner_name=CASE WHEN plan.revision=excluded.revision THEN coalesce(excluded.partner_name,plan.partner_name) ELSE excluded.partner_name END
 WHERE plan.revision<excluded.revision OR (plan.revision=excluded.revision AND plan.pro_until IS NOT DISTINCT FROM excluded.pro_until
 AND plan.place_grants=excluded.place_grants AND (plan.phones IS NULL OR plan.phones=excluded.phones)
 AND (plan.partner_name IS NULL OR excluded.partner_name IS NULL OR plan.partner_name=excluded.partner_name))`, p.Partner, p.Revision, p.Until, p.Phones, p.Name, p.Grants)
		if err == nil && tag.RowsAffected() == 0 {
			return errManagerConflict
		}
		return err
	}
	// Serializing by partner also protects the ten-code limit and concurrent
	// toggles. Replay does not mutate the plan, expose contacts or undo a toggle.
	var active, current bool
	err := tx.QueryRow(ctx, `SELECT coalesce(pro_until>statement_timestamp(),false),
 coalesce(revision=$2 AND pro_until IS NOT DISTINCT FROM $3::timestamptz AND phones=$4,false)
 FROM platform_manager.partner_plans WHERE partner_id=$1 FOR UPDATE`, p.Partner, p.Revision, p.Until, p.Phones).Scan(&active, &current)
	if errors.Is(err, pgx.ErrNoRows) {
		return errManagerConflict
	}
	if err != nil {
		return err
	}
	if p.Action != "read" {
		var same bool
		err = tx.QueryRow(ctx, `SELECT action=$3 AND code=$4 AND enabled=$5 FROM platform_manager.partner_promo_receipts
 WHERE partner_id=$1 AND key=$2`, p.Partner, p.Key, p.Action, p.Code, p.Enabled).Scan(&same)
		if err == nil {
			if !same {
				return errManagerConflict
			}
			return nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
	}
	if !current {
		return errManagerConflict
	}
	if p.Action == "read" {
		return nil
	}
	if !active {
		return errManagerPermission
	}
	if err := writePartnerPromo(ctx, tx, p); err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `INSERT INTO platform_manager.partner_promo_receipts(partner_id,key,action,code,enabled) VALUES($1,$2,$3,$4,$5)`,
		p.Partner, p.Key, p.Action, p.Code, p.Enabled)
	return err
}

func writePartnerPromo(ctx context.Context, tx pgx.Tx, p promoRequest) error {
	if p.Action == "toggle" {
		tag, err := tx.Exec(ctx, `UPDATE platform_manager.partner_promos SET enabled=$3 WHERE code=$1 AND partner_id=$2`, p.Code, p.Partner, p.Enabled)
		if err == nil && tag.RowsAffected() == 0 {
			return errManagerNotFound
		}
		return err
	}
	tag, err := tx.Exec(ctx, `INSERT INTO platform_manager.partner_promos(code,partner_id)
 SELECT $1,$2 WHERE (SELECT count(*) FROM platform_manager.partner_promos WHERE partner_id=$2)<10
 ON CONFLICT DO NOTHING`, p.Code, p.Partner)
	if err == nil && tag.RowsAffected() == 0 {
		var owned bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM platform_manager.partner_promos WHERE code=$1 AND partner_id=$2)`, p.Code, p.Partner).Scan(&owned); err != nil {
			return err
		}
		if owned {
			return nil
		}
		return errManagerInput
	}
	return err
}
