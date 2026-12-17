package productplatform

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	wire "github.com/sk1fy/amocrm-pro/internal/platformlifecycle"
)

const freeWidgetSource = "platform.free_widgets.v1"

type freeWidgetConfig struct {
	ActiveDays      int
	ObservationDays int
	Zone            *time.Location
	offerPermission func(freeOfferRecipient) freeOfferPermission
}

func defaultFreeWidgetConfig() freeWidgetConfig {
	return freeWidgetConfig{ActiveDays: 2, ObservationDays: 14, Zone: time.UTC}
}

func (o *ManagerOptions) freeWidgetConfig() freeWidgetConfig {
	cfg := defaultFreeWidgetConfig()
	if o == nil {
		return cfg
	}
	if o.WidgetActiveDays > 0 {
		cfg.ActiveDays = o.WidgetActiveDays
	}
	if o.WidgetObservationDays > 0 {
		cfg.ObservationDays = o.WidgetObservationDays
	}
	// The browser and usage ledger both deduplicate by UTC day irrespective of the manager display zone.
	return cfg
}

type freeWidgetContactPolicy struct {
	Present            bool       `json:"present"`
	Allowed            bool       `json:"contact_allowed"`
	Purpose            string     `json:"purpose"`
	Restriction        string     `json:"restriction"`
	ConsentVersion     *string    `json:"consent_version,omitempty"`
	RetentionUntil     *time.Time `json:"retention_until,omitempty"`
	InstallerSeparated bool       `json:"installer_separated"`
}

type freeWidgetInstaller struct {
	EmployeeID *string `json:"employee_id,omitempty"`
	Email      *string `json:"email,omitempty"`
}

type freeWidgetCycle struct {
	ID             uuid.UUID   `json:"id"`
	InstallationID uuid.UUID   `json:"installation_id"`
	Generation     int64       `json:"generation"`
	Kind           string      `json:"kind"`
	Confirmed      bool        `json:"confirmed"`
	StartedAt      time.Time   `json:"started_at"`
	EndedAt        *time.Time  `json:"ended_at,omitempty"`
	ReturnedAt     *time.Time  `json:"returned_at,omitempty"`
	ActiveDays     int         `json:"active_days"`
	Reinstalled    bool        `json:"reinstalled"`
	UsageDates     []time.Time `json:"usage_dates"`
	Source         string      `json:"source"`
}

type freeWidgetSummary struct {
	ProductID            uuid.UUID         `json:"product_id"`
	ProductCode          string            `json:"product_code"`
	ProductName          string            `json:"product_name"`
	Line                 string            `json:"line"`
	Status               string            `json:"status"`
	Source               string            `json:"source"`
	InstalledAt          *time.Time        `json:"installed_at,omitempty"`
	ConnectedAt          *time.Time        `json:"connected_at,omitempty"`
	LastUsedAt           *time.Time        `json:"last_used_at,omitempty"`
	UsageDates           []time.Time       `json:"usage_dates"`
	ActiveDays           int               `json:"active_days"`
	ThresholdActiveDays  int               `json:"threshold_active_days"`
	ObservationDays      int               `json:"observation_days"`
	ObservationStartedAt *time.Time        `json:"observation_started_at,omitempty"`
	ObservationComplete  bool              `json:"observation_complete"`
	ReinstallCount       int               `json:"reinstall_count"`
	EffectiveFreeAccess  *bool             `json:"effective_free_access,omitempty"`
	UsageState           string            `json:"usage_state"`
	Cycles               []freeWidgetCycle `json:"cycles"`
}

type freeWidgetOffer struct {
	ID          uuid.UUID  `json:"id"`
	ProductID   uuid.UUID  `json:"product_id"`
	ProductCode string     `json:"product_code"`
	ProductName string     `json:"product_name"`
	OfferKind   string     `json:"offer_kind"`
	Line        string     `json:"line"`
	Basis       string     `json:"basis"`
	Source      string     `json:"source"`
	ObservedAt  time.Time  `json:"observed_at"`
	FreshUntil  *time.Time `json:"fresh_until,omitempty"`
	Freshness   string     `json:"freshness"`
	Priority    int        `json:"priority"`
	Activity    string     `json:"activity"`
	State       string     `json:"state"`
	DecidedAt   *time.Time `json:"decided_at,omitempty"`
}

type freeWidgetProfile struct {
	State             string                  `json:"state"`
	Source            string                  `json:"source"`
	ObservedAt        time.Time               `json:"observed_at"`
	ErrorCode         string                  `json:"error_code,omitempty"`
	Domain            *string                 `json:"domain,omitempty"`
	Company           *string                 `json:"company,omitempty"`
	ActiveUsers       *int                    `json:"active_users,omitempty"`
	Tariff            *string                 `json:"tariff,omitempty"`
	LicenseUntil      *time.Time              `json:"license_until,omitempty"`
	ThresholdActive   int                     `json:"threshold_active_days"`
	ObservationDays   int                     `json:"observation_days"`
	Contact           freeWidgetContactPolicy `json:"contact"`
	Installer         *freeWidgetInstaller    `json:"installer,omitempty"`
	Widgets           []freeWidgetSummary     `json:"widgets"`
	Offers            []freeWidgetOffer       `json:"offers"`
	OfferExclusion    string                  `json:"offer_exclusion,omitempty"`
	OfferSource       string                  `json:"offer_source,omitempty"`
	CatalogObservedAt *time.Time              `json:"catalog_observed_at,omitempty"`
}

// A contact supplied to activate a widget is not marketing consent. An approved
// source must independently attest the current recipient, purpose and expiry.
// No such source is enabled by default.
type freeOfferRecipient struct {
	Account, Episode uuid.UUID
	UserID           int64
}

type freeOfferPermission struct {
	Recipient      freeOfferRecipient
	ConsentVersion string
	RetentionUntil time.Time
	Until          time.Time
	OptedOut       bool
}

type freeEpisode struct {
	id, product                 uuid.UUID
	code, name                  string
	cycle                       freeWidgetCycle
	current, authorized, review bool
	installer                   freeWidgetInstaller
	contactUser                 *int64
	contactVersion              *string
	contactAt                   *time.Time
}

// Use the same verified account scope and disconnect ordering as the manager
// directory. A newer inventory observation may further restrict a live cursor.
// Group usage by installation AND generation before comparing calendar dates.
const freeEpisodeQuery = `
 SELECT e.id,m.product_id,p.code,COALESCE(p.display_name,p.code),
        e.installation_id,e.generation,e.opened_at,e.closed_at,
        m.current AND e.generation=m.generation AND dir.lifecycle='current',
        COALESCE(p.availability IN ('active','pilot') AND p.catalog_version IS NOT NULL
          AND m.authorization_sequence>0 AND m.effective_authorization='authorized'
          AND dir.authorization='authorized',false),
        e.installed_by::text,e.installer_email,
        c.amo_user_id,c.consent_version,c.activated_at,
        COALESCE(d.kind IN ('disconnect_review','disconnect_received'),false),
        h.reinstalled,h.reauthorized,u.days
 FROM platform_manager.account_memberships m
 JOIN platform_lifecycle.products p ON p.id=m.product_id
 JOIN platform_lifecycle.episodes e ON e.installation_id=m.installation_id
 JOIN platform_manager.installation_directory dir ON dir.id=e.id
 LEFT JOIN platform_manager.installation_contacts c ON c.episode_id=e.id
 LEFT JOIN LATERAL (
   SELECT d.kind FROM platform_lifecycle.current_disconnect d
   WHERE d.installation_id=e.installation_id AND d.generation=e.generation
   ORDER BY COALESCE(d.received_at,d.occurred_at) DESC,(d.kind='disconnect_received') ASC,
            d.occurred_at DESC,d.event_id DESC LIMIT 1
 ) d ON true
 CROSS JOIN LATERAL (
   SELECT COALESCE(bool_or(h.kind='reinstalled' AND e.generation>1),false) AS reinstalled,
          max(h.occurred_at) FILTER (WHERE h.kind='reauthorized') AS reauthorized
   FROM platform_lifecycle.history h WHERE h.episode_id=e.id
 ) h
 CROSS JOIN LATERAL (
   SELECT COALESCE(array_agg(w.applied_at ORDER BY w.applied_at),'{}') AS days
   FROM platform_lifecycle.widget_usage_events w
   WHERE w.account_id=m.account_id AND w.product_id=m.product_id
     AND w.installation_id=e.installation_id AND w.generation=e.generation
     AND w.product_code=p.code AND w.applied_at>=e.opened_at
     AND w.applied_at<=LEAST($2::timestamptz,e.closed_at) AND w.observed_at<=$2
 ) u
 WHERE m.account_id=$1 AND p.line='FREE' AND p.code IN ($3,$4)
 ORDER BY p.code,e.generation`

func readFreeEpisodes(ctx context.Context, db accountScopeReader, accountID uuid.UUID, now time.Time) ([]freeEpisode, error) {
	rows, err := db.Query(ctx, freeEpisodeQuery, accountID, now, wire.UsageProductCompactFields, wire.UsageProductClientAvatar)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (freeEpisode, error) {
		var ep freeEpisode
		cycle := &ep.cycle
		err := row.Scan(&ep.id, &ep.product, &ep.code, &ep.name,
			&cycle.InstallationID, &cycle.Generation, &cycle.StartedAt, &cycle.EndedAt,
			&ep.current, &ep.authorized, &ep.installer.EmployeeID, &ep.installer.Email,
			&ep.contactUser, &ep.contactVersion, &ep.contactAt, &ep.review,
			&cycle.Reinstalled, &cycle.ReturnedAt, &cycle.UsageDates)
		if err != nil {
			return ep, err
		}
		cycle.ID = widgetCycleID(ep.product, cycle.InstallationID, cycle.Generation)
		cycle.Source = "oauth"
		cycle.StartedAt = cycle.StartedAt.UTC()
		cycle.EndedAt = managerUTC(cycle.EndedAt)
		cycle.ReturnedAt = managerUTC(cycle.ReturnedAt)
		for i := range cycle.UsageDates {
			cycle.UsageDates[i] = cycle.UsageDates[i].UTC()
		}
		cycle.ActiveDays = len(cycle.UsageDates)
		return ep, nil
	})
}

// Cycle dates describe that episode's complete history. Only dates inside
// the current rolling UTC window can establish continued use or a return.
func summarizeFreeWidget(episodes []freeEpisode, cfg freeWidgetConfig, now time.Time, blocked bool) freeWidgetSummary {
	latest := episodes[len(episodes)-1]
	allowed := latest.current && latest.authorized && !blocked && latest.contactUser != nil
	summary := freeWidgetSummary{
		ProductID: latest.product, ProductCode: latest.code, ProductName: latest.name, Line: "FREE", Source: "oauth",
		InstalledAt:         managerUTC(&episodes[0].cycle.StartedAt),
		ThresholdActiveDays: cfg.ActiveDays, ObservationDays: cfg.ObservationDays,
		Status: "insufficient_data", UsageState: "insufficient_data",
		EffectiveFreeAccess: &allowed, UsageDates: []time.Time{},
	}
	for _, ep := range episodes {
		c := ep.cycle
		switch {
		case c.Reinstalled:
			c.Kind = "reinstalled"
			summary.ReinstallCount++
		case c.EndedAt != nil:
			c.Kind = "removed"
			if c.EndedAt.Sub(c.StartedAt) < 24*time.Hour && c.ActiveDays == 0 {
				c.Kind = "test"
			}
		case c.ReturnedAt != nil:
			c.Kind = "reconnected"
		case c.ActiveDays >= cfg.ActiveDays:
			c.Kind = "continued"
		default:
			c.Kind = "unconfirmed"
		}
		c.Confirmed = !ep.review && c.Kind != "unconfirmed"
		summary.Cycles = append(summary.Cycles, c)
	}
	// OAuth rotates inside an episode. Since Core records one fact per
	// generation and UTC day, a later login must not hide that day's fact.
	start := latest.cycle.StartedAt
	summary.ConnectedAt = managerUTC(&start)
	if returned := latest.cycle.ReturnedAt; returned != nil && returned.After(start) {
		summary.ConnectedAt = managerUTC(returned)
	}
	if !latest.current {
		summary.Status = "removed"
		return summary
	}
	now = now.UTC()
	floor := now.Truncate(24*time.Hour).AddDate(0, 0, 1-cfg.ObservationDays)
	summary.ObservationComplete = !now.Before(start.AddDate(0, 0, cfg.ObservationDays))
	if start.After(floor) {
		floor = start
	}
	summary.ObservationStartedAt = &floor
	for _, at := range latest.cycle.UsageDates {
		at = at.UTC()
		if at.Before(start) || at.After(now) {
			continue
		}
		summary.LastUsedAt = managerUTC(&at)
		if !at.Before(floor) {
			summary.UsageDates = append(summary.UsageDates, at)
		}
	}
	summary.ActiveDays = len(summary.UsageDates)
	switch {
	case latest.review:
		summary.Status, summary.UsageState = "review", "unconfirmed"
	case allowed && summary.ActiveDays >= cfg.ActiveDays:
		summary.Status, summary.UsageState = "active_usage", "confirmed"
	case summary.ObservationComplete && summary.ActiveDays == 0:
		summary.Status, summary.UsageState = "no_usage", "no_usage"
	}
	return summary
}

func loadFreeWidgetProfile(ctx context.Context, db accountScopeReader, accountID uuid.UUID, cfg freeWidgetConfig, now time.Time) (freeWidgetProfile, error) {
	now = now.UTC()
	profile := freeWidgetProfile{
		State: "available", Source: freeWidgetSource, ObservedAt: now,
		ThresholdActive: cfg.ActiveDays, ObservationDays: cfg.ObservationDays,
		Contact: freeWidgetContactPolicy{Purpose: "none", Restriction: "no_consent", InstallerSeparated: true},
		Widgets: []freeWidgetSummary{}, Offers: []freeWidgetOffer{},
	}
	if cfg.ActiveDays < 1 || cfg.ObservationDays < cfg.ActiveDays {
		return profile, errors.New("invalid widget observation threshold")
	}
	var classification *string
	var partner bool
	err := db.QueryRow(ctx, `
		SELECT i.current_domain,`+managerAccountName+`,
		       p.classification,
		       p.partner_name IS NOT NULL OR EXISTS(SELECT FROM platform_manager.partner_installation_owners o
		         WHERE o.account_id=a.id AND o.partner_id IS NOT NULL),
		       CASE WHEN u.fresh_until>$2 AND u.failure_code IS NULL THEN u.active_count END,l.tariff,l.license_until
		FROM platform_lifecycle.accounts a
		LEFT JOIN platform_manager.observed_account_identities i ON i.account_id=a.id
		LEFT JOIN platform_manager.account_profiles p ON p.account_id=a.id
		LEFT JOIN platform_manager.account_rosters u ON u.account_id=a.id
		LEFT JOIN platform_manager.account_amostart_licenses l ON l.account_id=a.id
		WHERE a.id=$1`, accountID, now).Scan(&profile.Domain, &profile.Company, &classification, &partner, &profile.ActiveUsers, &profile.Tariff, &profile.LicenseUntil)
	if err != nil {
		return profile, err
	}
	profile.LicenseUntil = managerUTC(profile.LicenseUntil)
	blocked := classification != nil && *classification == "Запрет работы"
	partner = partner || classification != nil && *classification == "Клиент партнёра"
	episodes, err := readFreeEpisodes(ctx, db, accountID, now)
	if err != nil {
		return profile, err
	}

	var recipient *freeEpisode
	var observed *freeWidgetSummary
	for len(episodes) > 0 {
		n := 1
		for n < len(episodes) && episodes[n].product == episodes[0].product {
			n++
		}
		widget := summarizeFreeWidget(episodes[:n], cfg, now, blocked)
		profile.Widgets = append(profile.Widgets, widget)
		latest := &episodes[n-1]
		episodes = episodes[n:]
		if !latest.current || latest.contactUser == nil {
			continue
		}
		// Choose an activated recipient from a qualifying current episode.
		// Never combine usage from one widget with another widget's contact.
		if recipient == nil || (widget.UsageState == "confirmed" && observed.UsageState != "confirmed") ||
			(widget.UsageState == observed.UsageState && latest.contactAt.After(*recipient.contactAt)) {
			recipient, observed = latest, &widget
		}
	}
	if recipient != nil {
		profile.Contact.Present = true
		profile.Contact.ConsentVersion = recipient.contactVersion
		profile.Contact.Purpose = "restricted"
		if recipient.installer.EmployeeID != nil || recipient.installer.Email != nil {
			profile.Installer = &recipient.installer
		}
	}
	switch {
	case blocked:
		profile.Contact.Restriction = "work_blocked"
		profile.OfferExclusion = "work_blocked"
	case partner:
		profile.OfferExclusion = "partner_account"
	case classification == nil || observed == nil || observed.UsageState != "confirmed":
		profile.OfferExclusion = "insufficient_data"
	case cfg.offerPermission == nil:
		profile.OfferExclusion = "no_consent"
	default:
		target := freeOfferRecipient{Account: accountID, Episode: recipient.id, UserID: *recipient.contactUser}
		permission := cfg.offerPermission(target)
		switch {
		case permission.OptedOut:
			profile.Contact.Restriction = "contact_opt_out"
			profile.OfferExclusion = "contact_opt_out"
		case permission.Recipient != target || permission.ConsentVersion == "" || !permission.Until.After(now) || !permission.RetentionUntil.After(now):
			profile.OfferExclusion = "no_consent"
		default:
			profile.Contact.Allowed = true
			profile.Contact.Purpose = "widget_offers"
			profile.Contact.Restriction = "none"
			profile.Contact.ConsentVersion = &permission.ConsentVersion
			profile.Contact.RetentionUntil = managerUTC(&permission.RetentionUntil)
			err = loadFreeWidgetOffers(ctx, db, accountID, &profile, *observed, now, permission.Until)
		}
	}
	return profile, err
}

// Only eligible catalog entries are considered. An uninstalled product may
// still have remaining time on a paid or trial term, or subscription coverage.
func loadFreeWidgetOffers(ctx context.Context, db accountScopeReader, accountID uuid.UUID, profile *freeWidgetProfile, widget freeWidgetSummary, now, permissionUntil time.Time) error {
	rows, err := db.Query(ctx, `
	  SELECT DISTINCT ON (p.line) p.id,p.code,p.display_name,p.line,p.catalog_version,p.catalog_policy_version
	  FROM platform_lifecycle.products p
	  WHERE p.catalog_version IS NOT NULL AND p.availability='active' AND p.line IN ('FREE','TOP','PRO')
	    AND NOT EXISTS(SELECT FROM platform_manager.account_product_directory d
	        WHERE d.account_id=$1 AND d.product_id=p.id AND d.current)
	    AND NOT EXISTS(SELECT FROM platform_lifecycle.terms t WHERE t.account_id=$1 AND t.product_id=p.id AND t.valid_until>$2)
	    AND NOT EXISTS(SELECT FROM platform_manager.subscription_terms t WHERE t.account_id=$1 AND t.product_id=p.id AND t.package_until>$2)
	  ORDER BY p.line,p.code,p.id`, accountID, now)
	if err != nil {
		return err
	}
	type candidate struct {
		id               uuid.UUID
		code, name, line string
		version, policy  int64
	}
	items, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (candidate, error) {
		var item candidate
		err := r.Scan(&item.id, &item.code, &item.name, &item.line, &item.version, &item.policy)
		return item, err
	})
	if err != nil {
		return err
	}
	source := widget.Cycles[len(widget.Cycles)-1]
	until := widget.UsageDates[len(widget.UsageDates)-widget.ThresholdActiveDays].UTC().Truncate(24*time.Hour).AddDate(0, 0, widget.ObservationDays)
	if permissionUntil.Before(until) {
		until = permissionUntil.UTC()
	}
	if profile.Contact.RetentionUntil.Before(until) {
		until = *profile.Contact.RetentionUntil
	}
	for _, item := range items {
		kind := item.line
		if item.line == "FREE" {
			kind = "widget"
		}
		offer := freeWidgetOffer{
			ProductID: item.id, ProductCode: item.code, ProductName: item.name, Line: item.line, OfferKind: kind,
			Source:     fmt.Sprintf("platform.catalog@%d/%d+platform.widget_usage@v1", item.version, item.policy),
			ObservedAt: now, FreshUntil: &until, Freshness: "fresh", State: "available", Priority: 2, Activity: "active_usage",
			Basis: fmt.Sprintf("Применение %s в течение %d дней за последние %d дней", widget.ProductCode, widget.ActiveDays, widget.ObservationDays),
		}
		if source.Reinstalled {
			offer.Priority, offer.Activity = 1, "returned_active_usage"
			offer.Basis = "После переустановки. " + offer.Basis
		}
		// Tie a decision to its exact cycle and catalog revision. A manager
		// cannot act on a stale proposal after a reinstall or catalog change.
		offer.ID = uuid.NewSHA1(uuid.NameSpaceURL, []byte(fmt.Sprintf("amocrm.platform.v1/offers/%s/%s/%s/%d/%s", accountID, source.ID, item.id, item.version, kind)))
		err := db.QueryRow(ctx, `SELECT state,decided_at FROM platform_manager.sales_offers
		  WHERE id=$1 AND account_id=$2 AND product_id=$3`, offer.ID, accountID, item.id).Scan(&offer.State, &offer.DecidedAt)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		offer.DecidedAt = managerUTC(offer.DecidedAt)
		profile.Offers = append(profile.Offers, offer)
	}
	if len(profile.Offers) == 0 {
		profile.OfferExclusion = "no_catalog_offers"
		return nil
	}
	profile.OfferSource = "platform.catalog+platform.widget_usage"
	profile.CatalogObservedAt = &now
	return nil
}

func widgetCycleID(product, installation uuid.UUID, generation int64) uuid.UUID {
	payload := fmt.Sprintf("amocrm.platform.v1/widget-cycle/%s/%s/%d", product, installation, generation)
	digest := sha256.Sum256([]byte(payload))
	var id uuid.UUID
	copy(id[:], digest[:16])
	id[6] = (id[6] & 0x0f) | 0x50
	id[8] = (id[8] & 0x3f) | 0x80
	return id
}

func attachFreeWidgetProfile(raw json.RawMessage, profile freeWidgetProfile) (json.RawMessage, error) {
	// The account details come from a PostgreSQL jsonb object. Keep the
	// provider observations byte-for-byte identical to the account list.
	object := bytes.TrimSpace(raw)
	if !json.Valid(object) || object[0] != '{' {
		return nil, errors.New("invalid account detail object")
	}
	encoded, err := json.Marshal(profile)
	if err != nil {
		return nil, err
	}
	result := make(json.RawMessage, 0, len(object)+len(encoded)+24)
	result = append(result, object[:len(object)-1]...)
	if len(bytes.TrimSpace(object[1:len(object)-1])) > 0 {
		result = append(result, ',')
	}
	result = append(result, `"free_widget_profile":`...)
	result = append(result, encoded...)
	return append(result, '}'), nil
}
