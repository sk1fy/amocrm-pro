package productplatform

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/sk1fy/amocrm-pro/internal/apicontract"
)

const (
	accountSnapshotRows      = 40000
	accountEmployeeSnapshots = 2
	accountGlobalSnapshots   = 8
	crmUsersSource           = "core.gateway.amocrm.users"
)

type accountFilters struct {
	Q, Sort           string
	Classification    []string
	Product           *uuid.UUID
	LicenseBefore     *time.Time
	UsersMin          *int
	UsersMax          *int
	Limit             int
	Page              int             `json:"-"`
	Portrait          *portraitFilter `json:"-"`
	DataGroup         string          `json:",omitempty"`
	Tariff            string          `json:",omitempty"`
	RenewalChannel    string          `json:",omitempty"`
	LicenseFrom       string          `json:",omitempty"`
	LicenseTo         string          `json:",omitempty"`
	ActivationEpisode *uuid.UUID      `json:",omitempty"`
}

func (f accountFilters) hash() [32]byte {
	body, _ := json.Marshal(f)
	if f.Portrait != nil {
		portrait, _ := json.Marshal(f.Portrait)
		body = append(append(append([]byte("portrait-search-v1\x00"), body...), 0), portrait...)
	}
	return sha256.Sum256(body)
}

type accountPage struct {
	Items           []json.RawMessage `json:"items"`
	Next            *string           `json:"next_cursor"`
	SnapshotAt      time.Time         `json:"snapshot_at"`
	QueryHash       string            `json:"query_hash"`
	Summary         accountSummary    `json:"summary"`
	ActivationPhone *string           `json:"activation_phone,omitempty"`
}

type accountSummary struct {
	Total    int                             `json:"total"`
	Overview map[string]accountOverviewGroup `json:"overview,omitempty"`
}

type accountOverviewGroup struct {
	Total            int            `json:"total"`
	ByClassification map[string]int `json:"by_classification"`
}

type accountSeek struct {
	Snapshot uuid.UUID
	Ordinal  int
}

const accountObservationJoins = `
	LEFT JOIN platform_manager.observed_account_identities i USING(account_id)
	LEFT JOIN platform_manager.account_rosters u USING(account_id)
	LEFT JOIN platform_manager.account_profiles p USING(account_id)
	LEFT JOIN platform_manager.account_amostart_licenses l USING(account_id)
	LEFT JOIN (
		SELECT account_id,result_code FROM platform_manager.account_refresh_slots WHERE component='amostart'
	) ls USING(account_id)`

// amoCRM can return escaped account names. Decode the observed value once and
// preserve names entered by managers.
const observedAccountName = `replace(replace(i.display_name,'&quot;','"'),'&amp;','&')`
const managerAccountName = `COALESCE(p.display_name,` + observedAccountName + `)`

const rosterObservationState = `
	CASE WHEN u.observed_at IS NULL THEN 'unknown'
		WHEN u.failure_code IS NOT NULL OR u.fresh_until<=transaction_timestamp() THEN 'stale'
		ELSE 'fresh' END`

const rosterObservationFields = `
	'state',` + rosterObservationState + `,
	'source','` + crmUsersSource + `',
	'observed_at',u.observed_at,'fresh_until',u.fresh_until,'evidence_id',u.evidence_id,'error_code',u.failure_code`

const rosterSummaryObservation = `jsonb_strip_nulls(jsonb_build_object(` + rosterObservationFields + `,
	'value',CASE WHEN u.roster IS NOT NULL THEN jsonb_build_object(
		'active',u.active_count,'total',jsonb_array_length(u.roster)
	) END))`

const amoStartObservationFields = `
	'state',CASE WHEN l.observed_at IS NULL AND (ls.account_id IS NULL OR ls.result_code='amostart_not_configured') THEN 'unsupported'
		WHEN l.observed_at IS NULL THEN 'unknown'
		WHEN ls.result_code IS NOT NULL OR l.observed_at+interval '24 hours'<=transaction_timestamp() THEN 'stale'
		ELSE 'fresh' END,
	'source','amoSTART','observed_at',l.observed_at,'fresh_until',l.observed_at+interval '24 hours',
	'evidence_id',l.evidence_id,'error_code',ls.result_code`

const licenseObservation = `jsonb_strip_nulls(jsonb_build_object(` + amoStartObservationFields + `,
	'value',CASE WHEN l.observed_at IS NOT NULL THEN jsonb_build_object(
		'license_until',l.license_until,'tariff',l.tariff
	) END))`

const accountSummaryJSON = `jsonb_build_object(
	'account_id',a.account_id,'amo_account_id',a.amo_account_id::text,'current_domain',i.current_domain,
	'domain_aliases',(SELECT array_agg(d.domain ORDER BY d.domain) FROM platform_manager.account_domains d
		WHERE d.account_id=a.account_id AND d.domain<>i.current_domain),
	'display_name',` + managerAccountName + `,'classification',p.classification,'partner_name',p.partner_name,'version',COALESCE(p.version,1),
	'checks',COALESCE((SELECT jsonb_agg(jsonb_strip_nulls(jsonb_build_object(
        'component', CASE s.component WHEN 'license' THEN 'identity' ELSE s.component END,
        'attempted_at',s.attempted_at,'succeeded_at',COALESCE(s.succeeded_at,CASE s.component WHEN 'users' THEN u.observed_at WHEN 'license' THEN i.observed_at END),
        'next_check_at',s.next_check_at,'reason',s.result_code)) ORDER BY s.component)
        FROM platform_manager.account_refresh_slots s WHERE s.account_id=a.account_id AND s.component IN ('installations','license','users')),'[]'::jsonb),
    'active_products_count',a.active_products_count,'license',` + licenseObservation + `,
	'active_users',jsonb_strip_nulls(jsonb_build_object('value',u.active_count,` + rosterObservationFields + `)))`

const accountLicenseJSON = `jsonb_strip_nulls(jsonb_build_object(
    'amo_license_status',` + amoLicenseStatusJSON + `,'license_ends_on',license_terms.ends_on))`

const accountListJSON = accountSummaryJSON + ` || ` + accountLicenseJSON + ` || jsonb_strip_nulls(jsonb_build_object(
    'time_zone',i.time_zone,'widget_tariffs',to_jsonb(COALESCE(tariffs.items,ARRAY[]::text[])),
    'data_group',status.data_group,'renewal_channel',renewal.channel))`

const accountStatusJoin = `
    CROSS JOIN LATERAL (
        SELECT CASE
            WHEN p.classification='Запрет работы' THEN 'blocked'
            WHEN u.observed_at IS NOT NULL AND u.failure_code IS NULL
                 AND u.fresh_until>transaction_timestamp()
                 AND EXISTS (SELECT FROM platform_manager.account_read_sources m WHERE m.account_id=a.account_id)
                THEN 'receiving'
            ELSE 'no_data'
        END AS data_group
    ) status`

const lastLicenseRenewal = `(SELECT h.renewal_channel FROM platform_manager.account_license_history h
    WHERE h.account_id=a.account_id AND h.source='amoSTART' AND h.license_until>h.previous_until
    ORDER BY h.recorded_at DESC,h.id DESC LIMIT 1)`

const accountRenewalJoin = `
    CROSS JOIN LATERAL (SELECT NULLIF(` + lastLicenseRenewal + `,'unknown') AS channel) renewal`

const accountTariffsJoin = `
    LEFT JOIN LATERAL (
        SELECT array_agg(DISTINCT COALESCE(product.line,'trial') ORDER BY COALESCE(product.line,'trial')) AS items
        FROM platform_manager.account_product_directory d JOIN platform_lifecycle.products product ON product.id=d.product_id
        WHERE d.account_id=a.account_id AND d.current
    ) tariffs ON true`

func accountOverview(ctx context.Context, tx pgx.Tx) (map[string]accountOverviewGroup, error) {
	rows, err := tx.Query(ctx, `
        SELECT status.data_group,COALESCE(license_group.segment,''),COALESCE(p.classification,'unclassified'),count(*)::integer
        FROM platform_manager.visible_accounts a `+accountObservationJoins+accountStatusJoin+accountLicenseTermsJoins+`
        GROUP BY 1,2,3`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	overview := make(map[string]accountOverviewGroup, 6)
	for _, group := range []string{"all", "receiving", "no_data", "blocked", "trial", "expired"} {
		overview[group] = accountOverviewGroup{ByClassification: map[string]int{}}
	}
	for rows.Next() {
		var group, licenseGroup, classification string
		var count int
		if err := rows.Scan(&group, &licenseGroup, &classification, &count); err != nil {
			return nil, err
		}
		for _, key := range []string{"all", group, licenseGroup} {
			if key == "" {
				continue
			}
			value := overview[key]
			value.Total += count
			value.ByClassification[classification] += count
			overview[key] = value
		}
	}
	return overview, rows.Err()
}

func accountOrder(sort string) string {
	switch sort {
	case "current_domain":
		return "lower(i.current_domain) NULLS LAST, a.amo_account_id, a.account_id"
	case "display_name":
		return "lower(" + managerAccountName + ") NULLS LAST, a.amo_account_id, a.account_id"
	case "license_until":
		return "l.license_until NULLS LAST, a.amo_account_id, a.account_id"
	case "-license_until":
		return "l.license_until DESC NULLS LAST, a.amo_account_id, a.account_id"
	default:
		return "a.amo_account_id, a.account_id"
	}
}

func (s managerStore) listAccounts(ctx context.Context, actor managerActor, f accountFilters, after accountSeek) (accountPage, accountSeek, error) {
	queryHash := f.hash()
	page := accountPage{QueryHash: hex.EncodeToString(queryHash[:])}
	for range 3 {
		var next accountSeek
		var err error
		page, next, err = s.accountSnapshot(ctx, actor, f, after, page, queryHash)
		var dbErr *pgconn.PgError
		if !errors.As(err, &dbErr) || dbErr.Code != "40001" || ctx.Err() != nil {
			return page, next, err
		}
	}
	return page, accountSeek{}, errManagerSnapshotLimit
}

func (s managerStore) accountSnapshot(ctx context.Context, actor managerActor, f accountFilters, after accountSeek,
	page accountPage, queryHash [32]byte) (accountPage, accountSeek, error) {
	options := pgx.TxOptions{IsoLevel: pgx.RepeatableRead}
	if after.Snapshot != uuid.Nil {
		options.AccessMode = pgx.ReadOnly
	}
	tx, err := s.pool.BeginTx(ctx, options)
	if err != nil {
		return page, accountSeek{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	page.ActivationPhone, err = readActivationPhone(ctx, tx, f.ActivationEpisode)
	if err != nil {
		return page, accountSeek{}, err
	}
	// Expire snapshots that stored the former classification-based renewal data.
	snapshotKey := append([]byte("license-history-v1\x00"), queryHash[:]...)
	if page.ActivationPhone != nil {
		// Bind only the stored snapshot to the resolved contact.
		snapshotKey = append(snapshotKey, (*page.ActivationPhone)...)
	}
	snapshotQueryHash := sha256.Sum256(snapshotKey)
	if after.Snapshot != uuid.Nil {
		return continueAccounts(ctx, tx, actor, f, after, page, snapshotQueryHash)
	}
	// A concurrent writer changes this row, making a stale repeatable read retry
	// before its admission count can exceed the database-wide storage bound.
	if _, err = tx.Exec(ctx, `UPDATE platform_manager.account_snapshot_admission SET marker=NOT marker WHERE id`); err != nil {
		return page, accountSeek{}, err
	}
	from, listArgs, err := accountSelection(ctx, tx, f, page)
	if err != nil {
		return page, accountSeek{}, err
	}
	err = tx.QueryRow(ctx, `
		SELECT transaction_timestamp(),count(*)::integer
		FROM (SELECT 1 `+from+` LIMIT $12) matching`,
		listArgs(accountSnapshotRows+1)...).Scan(&page.SnapshotAt, &page.Summary.Total)
	if err != nil {
		return page, accountSeek{}, err
	}
	page.SnapshotAt = page.SnapshotAt.UTC()
	if page.Summary.Total > accountSnapshotRows {
		return page, accountSeek{}, errManagerSnapshotLimit
	}
	page.Summary.Overview, err = accountOverview(ctx, tx)
	if err != nil {
		return page, accountSeek{}, err
	}
	if page.Summary.Total <= f.Limit {
		rows, err := tx.Query(ctx, `SELECT `+accountListJSON+from+` ORDER BY `+accountOrder(f.Sort)+` LIMIT $12`,
			listArgs(f.Limit)...)
		if err != nil {
			return page, accountSeek{}, err
		}
		page.Items, err = pgx.CollectRows(rows, pgx.RowTo[json.RawMessage])
		if err != nil {
			return page, accountSeek{}, err
		}
		return page, accountSeek{}, tx.Commit(ctx)
	}
	snapshot := uuid.New()
	if err = saveAccountSnapshot(ctx, tx, snapshot, actor, page, snapshotQueryHash); err != nil {
		return page, accountSeek{}, err
	}
	_, err = tx.Exec(ctx, `
		INSERT INTO platform_manager.account_snapshot_items(snapshot_id,ordinal,item)
		SELECT $12,row_number() OVER (ORDER BY `+accountOrder(f.Sort)+`)::integer,`+accountListJSON+from,
		listArgs(snapshot)...)
	if err != nil {
		return page, accountSeek{}, err
	}
	page.Items, err = readAccountSnapshotItems(ctx, tx, accountSeek{Snapshot: snapshot}, f.Limit)
	if err != nil {
		return page, accountSeek{}, err
	}
	return page, accountSeek{Snapshot: snapshot, Ordinal: f.Limit}, tx.Commit(ctx)
}

func saveAccountSnapshot(ctx context.Context, tx pgx.Tx, id uuid.UUID, actor managerActor,
	page accountPage, queryHash [32]byte) error {
	if _, err := tx.Exec(ctx, `
		DELETE FROM platform_manager.account_snapshots WHERE expires_at<=transaction_timestamp()
		  OR id IN (
			SELECT id FROM platform_manager.account_snapshots WHERE subject_id=$1
			ORDER BY expires_at DESC,id DESC OFFSET $2
		  )`, actor.Subject, accountEmployeeSnapshots-1); err != nil {
		return err
	}
	var total int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM platform_manager.account_snapshots`).Scan(&total); err != nil {
		return err
	}
	if total >= accountGlobalSnapshots {
		return errManagerSnapshotLimit
	}
	_, err := tx.Exec(ctx, `
		INSERT INTO platform_manager.account_snapshots(id,subject_id,grants_version,query_hash,scope_hash,snapshot_at,expires_at,total,overview)
		VALUES($1,$2,$3,$4,`+approvedScopeHash+`,$5,$6,$7,$8)`, id, actor.Subject, actor.GrantsVersion,
		queryHash[:], page.SnapshotAt, page.SnapshotAt.Add(managerSnapshotTTL), page.Summary.Total, page.Summary.Overview)
	return err
}

const accountListJoins = `
	FROM platform_manager.visible_accounts a ` + accountObservationJoins + accountStatusJoin + accountRenewalJoin + accountTariffsJoin + accountLicenseTermsJoins

const accountListWhere = `
	WHERE ($1='' OR strpos(a.amo_account_id::text,$1)>0 OR strpos(lower(` + managerAccountName + `),lower($1))>0
		OR strpos(lower(i.current_domain),lower($1))>0 OR strpos(lower(p.partner_name),lower($1))>0
		OR EXISTS (SELECT FROM platform_manager.account_domains d WHERE d.account_id=a.account_id
			AND d.domain<>i.current_domain AND strpos(lower(d.domain),lower($1))>0))
	  AND (COALESCE(cardinality($2::text[]),0)=0 OR COALESCE(p.classification,'unclassified')=ANY($2))
	  AND ($3::uuid IS NULL OR EXISTS (
		SELECT FROM platform_manager.account_product_directory p WHERE p.account_id=a.account_id AND p.product_id=$3))
	  AND ($4::timestamptz IS NULL OR l.license_until<$4)
	  AND ($5::integer IS NULL OR u.active_count>=$5)
	  AND ($6::integer IS NULL OR u.active_count<=$6)
      AND ($7='' OR status.data_group=$7 OR license_group.segment=$7)
      AND ($8='' OR $8=ANY(tariffs.items))
      AND ($9='' OR renewal.channel=$9)
      AND (NULLIF($10::text,'')::date IS NULL OR license_terms.ends_on>=NULLIF($10::text,'')::date)
      AND (NULLIF($11::text,'')::date IS NULL OR license_terms.ends_on<=NULLIF($11::text,'')::date)`

func continueAccounts(ctx context.Context, tx pgx.Tx, actor managerActor, f accountFilters, after accountSeek,
	page accountPage, queryHash [32]byte) (accountPage, accountSeek, error) {
	err := tx.QueryRow(ctx, `
		SELECT snapshot_at,total,overview FROM platform_manager.account_snapshots
		WHERE id=$1 AND subject_id=$2 AND grants_version=$3 AND query_hash=$4
		  AND expires_at>statement_timestamp() AND scope_hash=`+approvedScopeHash,
		after.Snapshot, actor.Subject, actor.GrantsVersion, queryHash[:]).Scan(&page.SnapshotAt, &page.Summary.Total, &page.Summary.Overview)
	if errors.Is(err, pgx.ErrNoRows) {
		return page, accountSeek{}, errManagerCursor
	}
	if err != nil {
		return page, accountSeek{}, err
	}
	page.SnapshotAt = page.SnapshotAt.UTC()
	if f.Page != 0 {
		after.Ordinal = (f.Page - 1) * f.Limit
		if after.Ordinal >= page.Summary.Total {
			return page, accountSeek{}, errManagerCursor
		}
	}
	page.Items, err = readAccountSnapshotItems(ctx, tx, after, f.Limit)
	if err != nil {
		return page, accountSeek{}, err
	}
	if len(page.Items) == 0 {
		return page, accountSeek{}, errManagerCursor
	}
	after.Ordinal += len(page.Items)
	if after.Ordinal == page.Summary.Total {
		after = accountSeek{}
	}
	return page, after, tx.Commit(ctx)
}

func readAccountSnapshotItems(ctx context.Context, tx pgx.Tx, after accountSeek, limit int) ([]json.RawMessage, error) {
	rows, err := tx.Query(ctx, `
		SELECT item FROM platform_manager.account_snapshot_items
		WHERE snapshot_id=$1 AND ordinal>$2 ORDER BY ordinal LIMIT $3`, after.Snapshot, after.Ordinal, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[json.RawMessage])
}

func readAccountDetail(ctx context.Context, db accountScopeReader, id uuid.UUID, actions []accountCapability) (json.RawMessage, int64, error) {
	return readAccountDetailWithReauthorization(ctx, db, id, actions, "")
}

func readAccountDetailWithReauthorization(ctx context.Context, db accountScopeReader, id uuid.UUID, actions []accountCapability, corePublicOrigin string) (json.RawMessage, int64, error) {
	var body json.RawMessage
	var version int64
	startURL := ""
	if corePublicOrigin != "" {
		startURL = corePublicOrigin + apicontract.OAuthStart.Path
	}
	err := db.QueryRow(ctx, `
		SELECT `+accountSummaryJSON+` || `+accountLicenseJSON+` || jsonb_build_object(
			'feedback_product_ids',ARRAY(SELECT product_id FROM platform_manager.widget_feedback WHERE account_id=a.account_id ORDER BY product_id),
            'note',p.note,'region',NULL,'time_zone',i.time_zone,
            'crm_users_summary',`+rosterSummaryObservation+`,
            'amostart',jsonb_strip_nulls(jsonb_build_object(`+amoStartObservationFields+`,'value',l.observed_at)),
            'license_history_count',(SELECT count(*) FROM platform_manager.account_license_history h WHERE h.account_id=a.account_id),
            'license_renewal_channel',COALESCE(`+lastLicenseRenewal+`,'unknown'),
            'capabilities',$2::jsonb)
			|| jsonb_strip_nulls(jsonb_build_object('identity_observed_at',i.observed_at,
                'widget_license',`+widgetLicenseDetailJSON+`,
                'technical_tariff',(SELECT t.numeric_value=$3 FROM platform_manager.account_tariff_fields t
                    WHERE t.account_id=a.account_id AND t.field='tariff_id'),
                'classification_change',(SELECT CASE WHEN c.current IS NOT DISTINCT FROM p.classification THEN
                    jsonb_build_object('occurred_at',c.occurred_at,'source',c.source,'previous',c.previous,'current',c.current,'reason',c.reason)
                    END FROM platform_manager.account_classification_changes c WHERE c.account_id=a.account_id
                    ORDER BY c.version DESC LIMIT 1),
                'market_reauthorization',CASE WHEN $4<>'' AND p.classification IS DISTINCT FROM 'Запрет работы' THEN (
                    SELECT jsonb_agg(jsonb_build_object(
                        'name',d.product_name,
                        'url',$4||'?installation_id='||d.installation_id::text||'&lifecycle_sequence='||
                            COALESCE(ci.lifecycle_sequence,k.sequence,0)::text
                    ) ORDER BY d.product_name,d.installation_id)
                    FROM platform_manager.installation_directory d
                    LEFT JOIN platform_lifecycle.cursors k ON k.installation_id=d.installation_id AND k.generation=d.generation
                    LEFT JOIN platform_manager.core_inventory ci ON ci.installation_id=d.installation_id
                      AND (k.sequence IS NULL OR ci.lifecycle_sequence>=k.sequence)
                    WHERE d.account_id=a.account_id AND d.lifecycle='current' AND d.authorization='reauth_required'
                ) END,
                'subscription',(SELECT to_jsonb(s)-ARRAY['account_id','version','action','valid_until'] FROM platform_manager.account_subscriptions s WHERE s.account_id=a.account_id),
                'previous_subscription',(SELECT jsonb_build_object('plan',r.plan,'ends_on',r.ends_on,'seats',r.seats,'deal_id',r.deal_id,
                     'changed_at',r.changed_at,'state','revoked') FROM platform_manager.account_subscription_revisions r
                     WHERE r.account_id=a.account_id AND action='revoke' ORDER BY version DESC LIMIT 1))),
			COALESCE(p.version,1)
		FROM platform_manager.visible_accounts a `+accountObservationJoins+accountLicenseTermsJoins+` WHERE a.account_id=$1`, id, actions, technicalAccountTariffID, startURL).Scan(&body, &version)
	if err != nil {
		return body, version, accountReadError(err)
	}
	return body, version, nil
}

// The live FREE profile is not part of a persisted command receipt. Only
// load it on a compatible, authorized account read.
func readAccountDetailConfigured(ctx context.Context, db accountScopeReader, id uuid.UUID, actions []accountCapability, corePublicOrigin string, cfg freeWidgetConfig) (json.RawMessage, int64, error) {
	body, version, err := readAccountDetailWithReauthorization(ctx, db, id, actions, corePublicOrigin)
	if err != nil {
		return body, version, err
	}
	profile, profileErr := loadFreeWidgetProfile(ctx, db, id, cfg, time.Now().UTC())
	if profileErr != nil {
		profile = freeWidgetProfile{
			State: "unavailable", Source: freeWidgetSource, ObservedAt: time.Now().UTC(),
			ErrorCode: "profile_source_unavailable", ThresholdActive: cfg.ActiveDays,
			ObservationDays: cfg.ObservationDays, Widgets: []freeWidgetSummary{}, Offers: []freeWidgetOffer{},
			Contact: freeWidgetContactPolicy{Purpose: "none", Restriction: "no_consent", InstallerSeparated: true},
		}
	}
	body, err = attachFreeWidgetProfile(body, profile)
	return body, version, err
}

func (s managerStore) accountCRMUsers(ctx context.Context, id uuid.UUID, active, admin *bool) (json.RawMessage, error) {
	var body json.RawMessage
	err := s.pool.QueryRow(ctx, `
		SELECT jsonb_strip_nulls(jsonb_build_object(`+rosterObservationFields+`,
			'value',CASE WHEN u.roster IS NOT NULL THEN
				COALESCE((SELECT jsonb_agg(item ORDER BY ordinal)
					FROM jsonb_array_elements(u.roster) WITH ORDINALITY AS filtered(item,ordinal)
					WHERE ($2::boolean IS NULL OR (item->>'is_active')::boolean=$2)
					  AND ($3::boolean IS NULL OR (item->>'is_admin')::boolean=$3)), '[]'::jsonb) END))
		FROM platform_manager.visible_accounts a LEFT JOIN platform_manager.account_rosters u USING(account_id)
		WHERE a.account_id=$1`, id, active, admin).Scan(&body)
	return body, accountReadError(err)
}

func (s managerStore) accountVisibleAt(ctx context.Context, id uuid.UUID) (time.Time, error) {
	var at time.Time
	err := s.pool.QueryRow(ctx, `SELECT transaction_timestamp() FROM platform_manager.visible_accounts WHERE account_id=$1`, id).Scan(&at)
	return at.UTC(), accountReadError(err)
}

func accountReadError(err error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return errManagerNotFound
	}
	return err
}

func accountSelection(ctx context.Context, tx pgx.Tx, f accountFilters, page accountPage) (string, func(any) []any, error) {
	args := []any{f.Q, f.Classification, f.Product, f.LicenseBefore, f.UsersMin, f.UsersMax, f.DataGroup, f.Tariff, f.RenewalChannel, f.LicenseFrom, f.LicenseTo}
	var activationArgs []any
	var activationPredicate string
	if page.ActivationPhone != nil {
		activationArgs = []any{*page.ActivationPhone}
		activationPredicate = ` AND a.account_id IN (
			WITH matching AS MATERIALIZED (
				SELECT DISTINCT inst.account_id` + visibleActivationContacts + `
				WHERE contact.phone=$13
			)
			SELECT account_id FROM matching
		)`
	}
	filterArgs, predicate, err := portraitAccountListPredicate(ctx, tx, f.Portrait, len(args)+len(activationArgs)+2)
	if err != nil {
		return "", nil, err
	}
	from := accountListJoins
	if f.Portrait != nil {
		from += ` LEFT JOIN platform_manager.account_portraits pf ON pf.account_id=a.account_id `
	}
	from += accountListWhere + activationPredicate + predicate
	listArgs := func(limitOrSnapshot any) []any {
		return append(append(append(args, limitOrSnapshot), activationArgs...), filterArgs...)
	}
	return from, listArgs, nil
}
