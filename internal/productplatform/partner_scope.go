package productplatform

import (
	"context"
	"encoding/json"
	"net/url"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	wire "github.com/sk1fy/amocrm-pro/internal/platformlifecycle"
)

type partnerScope struct {
	NoticeFacts   *[]json.RawMessage    `json:"notice_facts,omitempty"`
	Observed      time.Time             `json:"observed_at"`
	Products      []partnerProduct      `json:"products"`
	Installations []partnerInstallation `json:"installations"`
	Accounts      []json.RawMessage     `json:"accounts"`
}
type partnerProduct struct {
	Category    string    `json:"category,omitempty"`
	Description string    `json:"description,omitempty"`
	ID          uuid.UUID `json:"id"`
	Name        string    `json:"name"`
	Tier        string    `json:"tier"`
	Price       int64     `json:"price_rub,omitempty"`
	Trial       *int      `json:"trial_days,omitempty"`
	Install     string    `json:"install_url,omitempty"`
	Instruction string    `json:"instruction_url,omitempty"`
}

type partnerInstallation struct {
	OverLimit    bool       `json:"over_limit,omitempty"`
	AccessSource string     `json:"access_source,omitempty"`
	ID           uuid.UUID  `json:"episode_id"`
	Product      uuid.UUID  `json:"product_id"`
	Account      string     `json:"account_id"`
	Installed    time.Time  `json:"installed_at"`
	Until        *time.Time `json:"paid_until,omitempty"`
	Status       string     `json:"status"`
	Price        int64      `json:"price_rub,omitempty"`
	Renewal      bool       `json:"renewal"`
	Trial        bool       `json:"trial_available"`
	Approval     bool       `json:"approval_required"`

	account         uuid.UUID
	version, period int64
	source          string
}

// A quote without a tariff selector can only identify one flat annual tariff.
// Never round a fractional ruble or treat a seat price as the total.
func annualRub(options []productTariffOption) int64 {
	var price int64
	for _, o := range options {
		if o.Months != 12 {
			continue
		}
		if price != 0 || o.PerUser || o.PriceKopecks <= 0 || o.PriceKopecks%100 != 0 {
			return 0
		}
		price = o.PriceKopecks / 100
	}
	return price
}

func partnerCatalog(ctx context.Context, tx pgx.Tx) ([]partnerProduct, error) {
	rows, err := tx.Query(ctx, `SELECT p.id,p.display_name,p.line,r.rule,p.links,p.tariff_options,coalesce(copy.category,''),coalesce(copy.description,'')`+productFrom+`
 LEFT JOIN platform_manager.partner_catalog_copy copy ON copy.product_code=p.code
 WHERE p.availability='active' ORDER BY p.display_name,p.id`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (partnerProduct, error) {
		var p partnerProduct
		var rule string
		var links []productLink
		var options []productTariffOption
		if err := row.Scan(&p.ID, &p.Name, &p.Tier, &rule, &links, &options, &p.Category, &p.Description); err != nil {
			return p, err
		}
		p.Trial = trialForRule(rule).Days
		if p.Tier != "FREE" {
			p.Price = annualRub(options)
		}
		for _, link := range links {
			u, err := url.Parse(link.URL)
			if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil {
				continue
			}
			switch strings.ToLower(strings.TrimSpace(link.Label)) {
			case "установка", "установить", "ссылка на установку", "install":
				p.Install = link.URL
			case "инструкция", "документация", "instruction":
				p.Instruction = link.URL
			}
		}
		return p, nil
	})
}

const partnerFrom = `
 FROM platform_manager.partner_installation_owners d
 JOIN platform_manager.partner_account_places place ON place.account_id=d.account_id AND place.partner_id=d.partner_id
 JOIN platform_lifecycle.products p ON p.id=d.product_id
 LEFT JOIN platform_manager.account_profiles profile ON profile.account_id=d.account_id
 WHERE d.partner_id=$1
 AND profile.classification IS DISTINCT FROM 'Запрет работы'`

func partnerInstallations(ctx context.Context, tx pgx.Tx, p partnerRequest) ([]partnerInstallation, error) {
	rows, err := tx.Query(ctx, `SELECT d.id,d.product_id,d.amo_account_id::text,d.opened_at,d.account_id,
 d.valid_until,coalesce(d.term_source,''),d.entitlement_version,d."authorization",
 p.availability='active' AND p.line IN ('TOP','PRO'),p.tariff_options,
 (SELECT package_until FROM platform_manager.subscription_terms s WHERE s.account_id=d.account_id AND s.product_id=d.product_id),
 (SELECT max(version) FROM platform_manager.partner_extensions e WHERE e.account_id=d.account_id AND e.product_id=d.product_id AND e.action='purchase'),
 (SELECT max(version) FROM platform_manager.partner_extensions e WHERE e.account_id=d.account_id AND e.product_id=d.product_id AND e.action='trial'),
 (SELECT version FROM platform_manager.direct_widget_payments dp WHERE dp.account_id=d.account_id AND dp.product_id=d.product_id),
 statement_timestamp(),place.position > CASE WHEN $3 THEN place.capacity ELSE 3 END
 `+partnerFrom+`
 AND ($2::uuid IS NULL OR d.id=$2) ORDER BY d.opened_at DESC,d.id LIMIT 10001`, p.Partner, commandUUID(p.Episode), p.Pro)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (partnerInstallation, error) {
		var x partnerInstallation
		var auth string
		var sellable *bool
		var options []productTariffOption
		var packageUntil *time.Time
		var paid, trial, direct *int64
		var now time.Time
		if err := row.Scan(&x.ID, &x.Product, &x.Account, &x.Installed, &x.account, &x.Until, &x.source, &x.version, &auth,
			&sellable, &options, &packageUntil, &paid, &trial, &direct, &now, &x.OverLimit); err != nil {
			return x, err
		}
		if x.OverLimit {
			return partnerInstallation{ID: x.ID, Product: x.Product, Account: x.Account, account: x.account, Installed: x.Installed, OverLimit: true, Status: "Сверх лимита"}, nil
		}
		if paid != nil {
			x.period = *paid
		}
		if direct != nil && *direct > x.period {
			x.period = *direct
			x.Approval = true
		}
		x.Renewal = x.period > 0
		state := (accessProjection{until: x.Until, source: &x.source, packageUntil: packageUntil}).state(now)
		x.Until = state.ValidUntil
		// For expiry detection retain the last effective package deadline even
		// after the active access projection has fallen back to an older term.
		if p.NoticeSnapshot && packageUntil != nil && (x.Until == nil || packageUntil.After(*x.Until)) {
			x.Until = packageUntil
		}
		if state.Source != "none" {
			x.AccessSource = state.Source
		}
		switch {
		case auth != "authorized":
			x.Status = "Требуется авторизация"
		case state.Source == "subscription":
			x.Status = "Подписка"
		case !state.Active:
			x.Status = "Нет доступа"
		case x.source == "own_trial":
			x.Status = "Тест"
		default:
			x.Status = "Активен"
		}
		if sellable != nil && *sellable && auth == "authorized" && packageUntil == nil && x.version < wire.MaxPosition &&
			(x.source == "" || (renewalTerm{Until: x.Until, Source: x.source}).renewable()) {
			x.Trial = trial == nil || *trial < x.period
			percentage := int64(50)
			if x.Renewal {
				percentage = 60
			}
			price := annualRub(options) * percentage
			if price%100 == 0 {
				x.Price = price / 100
			}
		}
		return x, nil
	})
}

func readPartnerScope(ctx context.Context, tx pgx.Tx, p partnerRequest) (partnerScope, error) {
	var s partnerScope
	if err := tx.QueryRow(ctx, "SELECT transaction_timestamp()").Scan(&s.Observed); err != nil {
		return s, err
	}
	var err error
	if s.Products, err = partnerCatalog(ctx, tx); err != nil {
		return s, err
	}
	if s.Installations, err = partnerInstallations(ctx, tx, p); err != nil {
		return s, err
	}
	if len(s.Installations) > managerSnapshotRows {
		return s, errManagerQueryTooBroad
	}
	ids := make([]uuid.UUID, 0, len(s.Installations))
	locked := make([]uuid.UUID, 0)
	for _, x := range s.Installations {
		if x.OverLimit {
			locked = append(locked, x.account)
			continue
		}
		ids = append(ids, x.account)
	}
	// A disclosure is committed with its audit evidence before any bytes leave
	// Platform. Never return a raw user object, even when the roster gains fields.
	rows, err := tx.Query(ctx, `WITH scoped AS MATERIALIZED (
 SELECT a.account_id,a.amo_account_id,u.evidence_id,
 jsonb_build_object('id',a.amo_account_id::text,'domain',coalesce(i.current_domain,''),'name',`+managerAccountName+`,
 'license_fresh',CASE WHEN $8 THEN amo_license.state='paid' END,
 'users',u.active_count,'roster_state',`+rosterObservationState+`,'roster_observed_at',u.observed_at,
 'own_history',ARRAY(SELECT jsonb_build_object('product_id',h.product_id,'name',coalesce(prod.display_name,prod.code),
      'installed_at',h.opened_at,'removed_at',h.closed_at)
    FROM platform_manager.partner_closures h JOIN platform_lifecycle.products prod ON prod.id=h.product_id
    WHERE h.partner_id=$5 AND h.account_id=a.account_id ORDER BY h.closed_at DESC,h.episode_id),
 'history_complete',NOT EXISTS(SELECT FROM platform_lifecycle.account_products ap
    JOIN platform_lifecycle.episodes ep USING(installation_id)
    WHERE ap.account_id=a.account_id AND ep.closed_at IS NOT NULL
    AND NOT EXISTS(SELECT FROM platform_manager.partner_closures h WHERE h.episode_id=ep.id)),
 'data_at',greatest(i.observed_at,l.observed_at,u.observed_at),'tariff',l.tariff,'amo_until',license_terms.ends_on,
 'license_history',ARRAY(
   SELECT jsonb_build_object('id',h.id,'observed_at',h.observed_at,'previous_until',h.previous_until,
     'license_until',h.license_until,'duration_months',h.duration_months,'renewal_channel',h.renewal_channel)
   FROM platform_manager.account_license_history h WHERE h.account_id=a.account_id AND (NOT $8 OR h.source='amoSTART')
   ORDER BY h.recorded_at DESC,h.id DESC),
 'renewal_months',renewed.duration_months,'renewal_channel',renewed.renewal_channel) ||
 CASE WHEN $2 THEN jsonb_build_object(
 'market_at',market.observed_at,
 'market_epoch',CASE WHEN $8 THEN market.snapshot->>'source_epoch' END,
 'market_coverage',CASE WHEN $8 THEN market.snapshot->>'coverage' END,
 'market_exclusions',CASE WHEN $8 THEN market.snapshot->'excluded_codes' END,
 'has_widget_source',EXISTS(SELECT FROM platform_manager.account_read_sources src
    WHERE src.account_id=a.account_id AND NOT src.observation_only),
 'inventory_stale',coalesce((market.observed_at AT TIME ZONE 'Europe/Moscow')::date
    < (transaction_timestamp() AT TIME ZONE 'Europe/Moscow')::date,true),
 'inventory',(SELECT jsonb_agg(jsonb_build_object('code',CASE WHEN $8 THEN v.code END,'name',v.name,'owner',coalesce(publisher.publisher,v.owner),'active',v.active,
 'status_unknown',v.unconfirmed,
 'first_seen_at',v.first_seen_at,'removal_observed_at',CASE WHEN NOT v.active THEN v.removal_observed_at END)
 ORDER BY v.active DESC,v.name,v.code) FROM (
 SELECT d.product_code AS code,max(d.product_name) AS name,'ours' AS owner,bool_or(d.lifecycle='current') AS active,
 min(d.opened_at) AS first_seen_at,
 (array_agg(d.closed_at ORDER BY d.opened_at DESC,d.generation DESC,d.id DESC))[1] AS removal_observed_at,false AS unconfirmed
 FROM platform_manager.installation_directory d WHERE d.account_id=a.account_id GROUP BY d.product_code
 UNION ALL
 SELECT m.code,m.name,m.mark,m.active,m.first_seen_at,m.observed_at,
 m.active AND m.observed_at IS DISTINCT FROM market.observed_at FROM platform_manager.amo_market_facts m
 WHERE m.account_id=a.account_id AND NOT EXISTS(SELECT FROM platform_manager.installation_directory d
 WHERE d.account_id=a.account_id AND d.product_code=m.code)
 ) v LEFT JOIN platform_manager.partner_widget_publishers publisher ON publisher.product_code=v.code),
 'subscription_until',CASE WHEN issued.partner_id=$5 AND issued.valid_until>statement_timestamp() THEN issued.valid_until END,
 'subscription_seats',CASE WHEN issued.partner_id=$5 AND issued.valid_until>statement_timestamp() THEN issued.seats END,
 'suspension_at',CASE WHEN issued.partner_id=$5 AND issued.valid_until>statement_timestamp() THEN issued.over_limit_at+interval '48 hours' END,
 'subscription_reason',eligibility.reason,'subscription_available',eligibility.reason IS NULL,
 'widgets',ARRAY(SELECT DISTINCT d.product_name FROM platform_manager.installation_directory d
 WHERE d.account_id=a.account_id AND d.lifecycle='current' ORDER BY 1)) ELSE '{}'::jsonb END AS summary,
 CASE WHEN $6 AND (`+rosterObservationState+`)='fresh' THEN
 (SELECT jsonb_agg(jsonb_build_object('name',item->>'name',
     'email',CASE WHEN u.admin_contact_evidence=u.evidence_id THEN u.admin_contacts->(item->>'id')->>'email' END,
     'phone',CASE WHEN u.admin_contact_evidence=u.evidence_id THEN u.admin_contacts->(item->>'id')->>'phone' END)
     ORDER BY item->>'name',item->>'id')
 FROM jsonb_array_elements(u.roster) item
 WHERE item->>'is_admin'='true' AND item->>'is_active'='true' AND item->>'name'<>'') END AS admins
 FROM platform_manager.visible_accounts a `+accountObservationJoins+accountLicenseTermsJoins+partnerSubscriptionJoins("$5")+`
 LEFT JOIN platform_manager.amo_market_outbox market ON market.account_id=a.account_id
 LEFT JOIN LATERAL (
   SELECT h.duration_months,h.renewal_channel FROM platform_manager.account_license_history h
   WHERE h.account_id=a.account_id AND h.source='amoSTART' AND h.license_until>h.previous_until
   ORDER BY h.recorded_at DESC,h.id DESC LIMIT 1
 ) renewed ON true
 WHERE a.account_id=ANY($1)
 ), audit AS (
 INSERT INTO platform_manager.partner_admin_reads(request_id,partner_id,account_id,roster_evidence_id,admin_count)
 SELECT $3,$5,account_id,evidence_id,jsonb_array_length(admins) FROM scoped WHERE admins IS NOT NULL
 )
 SELECT payload FROM (
 SELECT amo_account_id,jsonb_strip_nulls(summary || jsonb_build_object('admins',admins)) AS payload FROM scoped
 UNION ALL
 SELECT a.amo_account_id,jsonb_build_object('id',a.amo_account_id::text,'domain',coalesce(i.current_domain,''),'over_limit',true)
 FROM platform_lifecycle.accounts a LEFT JOIN platform_manager.account_identities i ON i.account_id=a.id
 WHERE a.id=ANY($7)
 ) listed ORDER BY amo_account_id`, ids, p.Pro, p.Request, p.Active, p.Partner, (p.Pro || p.IncludeAdmins) && !p.InventorySnapshot && !p.NoticeSnapshot, locked, p.NoticeSnapshot)
	if err != nil {
		return s, err
	}
	s.Accounts, err = pgx.CollectRows(rows, pgx.RowTo[json.RawMessage])
	if err == nil && p.NoticeSnapshot {
		var facts []json.RawMessage
		facts, err = noticeFacts(ctx, tx, p)
		s.NoticeFacts = &facts
	}
	return s, err
}

// Never infer a removal from absence, or a direct installation from inherited ownership.
func noticeFacts(ctx context.Context, tx pgx.Tx, p partnerRequest) ([]json.RawMessage, error) {
	rows, err := tx.Query(ctx, `WITH owned AS (
 SELECT d.id,d.amo_account_id,d.product_id,d.entitlement_version,place.connected_at,
 CASE WHEN r.new_client AND initial.accessible THEN 'referral' WHEN r.episode_id IS NULL AND c.phone=ANY(plan.phones) THEN 'phone' END AS topic,
 coalesce(r.created_at,c.activated_at,d.opened_at) AS started,
 CASE WHEN r.new_client AND initial.contact_allowed AND $2 AND plan.pro_until>statement_timestamp() AND place.position<=place.capacity THEN c.name END AS client,
 CASE WHEN r.new_client AND initial.contact_allowed AND $2 AND plan.pro_until>statement_timestamp() AND place.position<=place.capacity THEN c.phone END AS phone
 FROM platform_manager.partner_installation_owners d
 JOIN platform_manager.partner_plans plan ON plan.partner_id=d.partner_id
 JOIN platform_manager.partner_account_places place ON place.partner_id=d.partner_id AND place.account_id=d.account_id
 LEFT JOIN platform_manager.installation_contacts c ON c.episode_id=d.id
 LEFT JOIN platform_manager.partner_redemptions r ON r.episode_id=d.id
 LEFT JOIN platform_manager.partner_referral_access initial ON initial.episode_id=d.id
 LEFT JOIN platform_manager.account_profiles profile ON profile.account_id=d.account_id
 WHERE d.partner_id=$1 AND profile.classification IS DISTINCT FROM 'Запрет работы')
 SELECT jsonb_strip_nulls(jsonb_build_object('episode',id,'account',amo_account_id::text,'product',product_id,
 'connected',connected_at,'version',entitlement_version,'topic',topic,'at',started,'client',client,'phone',phone)) FROM owned
 UNION ALL
 SELECT jsonb_build_object('topic','seats','account',a.amo_account_id::text,'at',sc.observed_at,
 'before',sc.previous_count,'after',sc.new_count,'version',sc.check_number)
 FROM platform_manager.partner_account_places place
 JOIN platform_manager.partner_seat_changes sc ON sc.account_id=place.account_id
 JOIN platform_lifecycle.accounts a ON a.id=place.account_id
 WHERE place.partner_id=$1 AND $2 AND place.position<=place.capacity
 AND sc.observed_at>=greatest(place.connected_at,transaction_timestamp()-interval '7 days')
 UNION ALL
 SELECT jsonb_build_object('episode',h.episode_id,'account',a.amo_account_id::text,'product',h.product_id,'topic','removed','at',h.closed_at)
 FROM platform_manager.partner_closures h JOIN platform_lifecycle.accounts a ON a.id=h.account_id
 LEFT JOIN platform_manager.account_profiles profile ON profile.account_id=h.account_id
 WHERE h.partner_id=$1 AND h.accessible AND h.closed_at>=transaction_timestamp()-interval '7 days'
 AND profile.classification IS DISTINCT FROM 'Запрет работы'`, p.Partner, p.Pro)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[json.RawMessage])
}
