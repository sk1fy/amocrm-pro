package storage

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const Database = "amocrm_platform"

type Role string

const (
	Owner  Role = "platform_owner"
	Access Role = "platform_access"
	Jobs   Role = "platform_jobs"
)

func verifyIdentity(ctx context.Context, conn *pgx.Conn, role Role) error {
	var valid bool
	err := conn.QueryRow(ctx, `SELECT current_database() = $1 AND session_user = $2 AND current_user = $2`, Database, string(role)).Scan(&valid)
	if err != nil || !valid {
		return errors.New("PostgreSQL database or role verification failed")
	}
	return nil
}

func Open(ctx context.Context, dsn string, role Role, maxConns int32) (*pgxpool.Pool, error) {
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, errors.New("invalid PostgreSQL connection configuration")
	}
	cfg.MaxConns = maxConns
	cfg.MinConns = 0
	cfg.MinIdleConns = 0
	cfg.ConnConfig.RuntimeParams["application_name"] = string(role)
	cfg.ConnConfig.RuntimeParams["search_path"] = "pg_catalog"
	if role == Owner {
		cfg.ConnConfig.RuntimeParams["search_path"] = "public"
	}
	if role == Access {
		cfg.ConnConfig.RuntimeParams["default_transaction_read_only"] = "on"
	}
	cfg.AfterConnect = func(ctx context.Context, conn *pgx.Conn) error {
		return verifyIdentity(ctx, conn, role)
	}

	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, errors.New("could not create PostgreSQL pool")
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, errors.New("could not connect to PostgreSQL with the configured role")
	}
	return pool, nil
}

func CheckAccess(ctx context.Context, pool *pgxpool.Pool) error {
	var ready bool
	err := pool.QueryRow(ctx, `SELECT ready AND has_table_privilege('platform_access.subscription_terms','SELECT') AND has_table_privilege('platform_access.free_widget_access','SELECT') FROM platform_access.runtime_probe`).Scan(&ready)
	if err != nil || !ready {
		return errors.New("access database is unavailable")
	}
	return nil
}

func CheckManager(ctx context.Context, pool *pgxpool.Pool) error {
	if _, err := pool.Exec(ctx, `
		SELECT a.account_id,p.version,p.partner_name,p.technical_classification_version,status_change.reason,
		       accounts_snapshot.overview,c.product_id,c.resource_id,pt.version,pt.people,calls.months,pipelines.report,pipelines.published_job_id,
               n.version,nr.version,t.version,ad.audit_date,term.entitlement_version,daily_check.payment_required_at,
		       catalog.catalog_version,catalog.catalog_policy_version,catalog.tariff_version,revision.version,
		       history.source_version,tariff.evidence,verified.rule,active.own_until,subscription.seats_warning,
		       event.source,event.id,event.kind,event.occurred_at,event.recorded_at,event.account_id,event.product_id,event.episode_id,
		       snapshot.route,snapshot.account_id,snapshot.query_hash,snapshot.scope_hash,snapshot.total,item.ordinal,item.source,item.event_id
		FROM platform_manager.visible_accounts a
		CROSS JOIN platform_manager.account_read_sources readable
        CROSS JOIN platform_manager.account_refresh_slots daily_check
        CROSS JOIN platform_manager.account_call_reports calls
        CROSS JOIN platform_manager.account_pipeline_reports pipelines
        CROSS JOIN platform_manager.installation_directory installation
		CROSS JOIN platform_manager.installation_contacts contact
		CROSS JOIN platform_manager.installation_deals deal
		CROSS JOIN platform_manager.installation_deal_retries retry
		CROSS JOIN platform_manager.account_profiles p
		CROSS JOIN platform_manager.account_amostart_licenses license
		CROSS JOIN platform_manager.account_license_history license_history
		CROSS JOIN platform_manager.account_classification_changes status_change
		CROSS JOIN platform_manager.account_snapshots accounts_snapshot
		CROSS JOIN platform_manager.commands c
		CROSS JOIN platform_manager.account_portraits pt
		CROSS JOIN platform_manager.portrait_niches n
		CROSS JOIN platform_manager.portrait_mark_changes pm
		CROSS JOIN platform_manager.portrait_niche_revision nr
		CROSS JOIN platform_manager.portrait_template t
		CROSS JOIN platform_manager.portrait_audit_dates ad
		CROSS JOIN platform_lifecycle.terms term
		CROSS JOIN platform_lifecycle.products catalog
		CROSS JOIN platform_manager.product_catalog_revision revision
		CROSS JOIN platform_lifecycle.product_trial_revisions history
		CROSS JOIN platform_lifecycle.verified_tariff_versions tariff
		CROSS JOIN platform_lifecycle.verified_trial_policies verified
		CROSS JOIN platform_manager.product_access active
		CROSS JOIN platform_manager.account_subscriptions subscription
		CROSS JOIN platform_manager.business_events event
		CROSS JOIN platform_manager.lifecycle_business_events diagnostic_event
		CROSS JOIN platform_manager.renewal_actors renewal_actor
		CROSS JOIN platform_manager.feed_snapshots snapshot
		CROSS JOIN platform_manager.feed_snapshot_items item
        CROSS JOIN platform_company.source_control company_control
        CROSS JOIN platform_company.product_workflow_heads workflow_head
        CROSS JOIN platform_company.installation_deal_settings_revisions deal_settings
		LIMIT 0`); err != nil {
		return errors.New("manager read schema is unavailable")
	}
	var allowed bool
	err := pool.QueryRow(ctx, `
		SELECT has_table_privilege('platform_manager.core_inventory','INSERT,DELETE')
           AND has_table_privilege('platform_manager.partner_catalog_copy','SELECT')
           AND has_column_privilege('platform_manager.account_rosters','admin_contacts','UPDATE')
           AND has_column_privilege('platform_manager.account_rosters','admin_contact_evidence','UPDATE')
           AND has_table_privilege('platform_manager.partner_subscriptions','SELECT')
           AND has_table_privilege('platform_manager.partner_subscriptions','INSERT')
           AND has_column_privilege('platform_manager.partner_subscriptions','over_limit_at','UPDATE')
           AND has_table_privilege('platform_manager.partner_extensions','SELECT')
           AND has_table_privilege('platform_manager.partner_extensions','INSERT')
           AND has_table_privilege('platform_manager.partner_admin_reads','INSERT')
           AND has_table_privilege('platform_manager.partner_plans','INSERT')
           AND has_column_privilege('platform_manager.partner_plans','phones','UPDATE')
           AND has_column_privilege('platform_manager.partner_plans','place_grants','UPDATE')
           AND has_column_privilege('platform_manager.partner_plans','partner_name','UPDATE')
           AND has_table_privilege('platform_manager.partner_profile_assignments','INSERT')
           AND has_table_privilege('platform_manager.partner_installation_owners','SELECT')
           AND has_table_privilege('platform_manager.partner_account_places','SELECT')
           AND has_table_privilege('platform_manager.partner_closures','SELECT')
           AND has_table_privilege('platform_manager.partner_closures','INSERT')
           AND has_table_privilege('platform_manager.partner_widget_publishers','SELECT')
           AND has_table_privilege('platform_manager.partner_promo_receipts','INSERT')
           AND has_table_privilege('platform_manager.partner_promo_receipts','SELECT')
           AND has_table_privilege('platform_manager.direct_widget_payments','SELECT')
           AND has_table_privilege('platform_manager.partner_purchase_rejections','SELECT')
           AND has_table_privilege('platform_manager.partner_purchase_rejections','INSERT')
           AND has_table_privilege('platform_manager.partner_promos','INSERT')
           AND has_table_privilege('platform_manager.partner_redemptions','INSERT')
           AND has_table_privilege('platform_manager.account_call_reports','SELECT,INSERT,UPDATE')
           AND has_table_privilege('platform_manager.account_pipeline_reports','SELECT,INSERT,UPDATE')
           AND has_table_privilege('platform_manager.pipeline_report_deletions','INSERT')
           AND has_column_privilege('platform_manager.account_refresh_slots','attempted_at','UPDATE')
           AND has_column_privilege('platform_manager.account_refresh_slots','payment_required_at','UPDATE')
           AND has_table_privilege('platform_manager.account_tariff_fields','SELECT')
           AND has_table_privilege('platform_manager.observed_account_identities','SELECT')
           AND has_column_privilege('platform_manager.account_domains','source','UPDATE')
           AND has_column_privilege('platform_manager.account_domains','observed_at','UPDATE')
           AND has_column_privilege('platform_manager.account_tariff_fields','trial_or_blocked_at','UPDATE')
           AND has_column_privilege('platform_manager.account_tariff_fields','value_changed_at','UPDATE')
           AND has_column_privilege('platform_jobs.jobs','max_attempts','UPDATE')
           AND has_table_privilege('platform_manager.account_subscription_revisions','INSERT')
           AND has_table_privilege('platform_manager.account_subscription_rosters','SELECT')
           AND has_table_privilege('platform_manager.account_subscription_rosters','INSERT')
           AND (SELECT bool_and(has_column_privilege('platform_manager.account_subscription_rosters',field,'UPDATE'))
                FROM unnest(ARRAY['check_number','active_count','observed_at','previous_active_count']) field)
           AND has_table_privilege('platform_manager.account_amostart_licenses','INSERT,UPDATE')
           AND has_table_privilege('platform_manager.account_license_history','SELECT,INSERT')
           AND (SELECT bool_and(has_table_privilege('platform_manager.account_amostart_tariffs', privilege))
                FROM unnest(ARRAY['SELECT','INSERT','UPDATE']) privilege)
           AND has_table_privilege('platform_manager.account_refresh_exclusions','SELECT')
           AND has_table_privilege('platform_manager.installation_widget_versions','SELECT')
           AND has_table_privilege('platform_manager.installation_widget_versions','INSERT')
           AND has_column_privilege('platform_manager.installation_widget_versions','widget_version','UPDATE')
           AND has_table_privilege('platform_manager.widget_feedback','SELECT')
           AND has_table_privilege('platform_manager.widget_feedback','INSERT')
           AND has_table_privilege('platform_manager.widget_feedback','DELETE')
           AND has_table_privilege('platform_manager.subscription_terms','SELECT')
           AND has_table_privilege('platform_company.generations','SELECT')
           AND (SELECT bool_and(has_column_privilege('platform_company.source_components',field,'UPDATE'))
                FROM unnest(ARRAY['latest_generation','latest_observed_at','latest_fresh_until','latest_source_state']) field)
           AND has_table_privilege('platform_company.product_workflow_revisions','INSERT')
           AND has_table_privilege('platform_company.installation_deal_settings_revisions','INSERT')
           AND has_column_privilege('platform_company.product_workflow_heads','version','UPDATE')
           AND has_function_privilege('platform_company.register_source(bigint,text)','EXECUTE')
           AND has_function_privilege('platform_company.enqueue_refresh(uuid,bigint,text,uuid,text)','EXECUTE')
           AND has_table_privilege('platform_lifecycle.diagnostics','SELECT')
           AND has_table_privilege('platform_lifecycle.diagnostics','INSERT')
           AND has_table_privilege('platform_lifecycle.current_disconnect','SELECT')
           AND has_table_privilege('platform_manager.free_widget_access','SELECT')
           AND has_table_privilege('platform_manager.lifecycle_business_events','SELECT')
           AND has_table_privilege('platform_lifecycle.widget_usage_events','SELECT')
           AND has_table_privilege('platform_lifecycle.widget_usage_events','INSERT')
           AND has_table_privilege('platform_manager.sales_offers','SELECT')
           AND has_table_privilege('platform_manager.sales_offers','INSERT')
           AND has_table_privilege('platform_manager.sales_offers','UPDATE')
		   AND has_table_privilege('platform_manager.business_events','SELECT')
		   AND has_table_privilege('platform_manager.feed_snapshots','SELECT')
		   AND has_table_privilege('platform_manager.feed_snapshots','INSERT')
		   AND has_table_privilege('platform_manager.feed_snapshots','DELETE')
		   AND has_table_privilege('platform_manager.feed_snapshot_items','SELECT')
		   AND has_table_privilege('platform_manager.feed_snapshot_items','INSERT')
		   AND has_column_privilege('platform_manager.account_snapshot_admission','marker','UPDATE')
		   AND has_column_privilege('platform_manager.account_profiles','partner_name','UPDATE')
		   AND has_column_privilege('platform_manager.account_profiles','technical_classification_version','UPDATE')
		   AND has_table_privilege('platform_manager.account_tariff_classification_changes','SELECT')
		   AND has_table_privilege('platform_manager.account_tariff_classification_changes','INSERT')
		   AND has_column_privilege('platform_manager.account_portraits','people','UPDATE')
		   AND has_table_privilege('platform_manager.account_change_events', 'INSERT')
		   AND has_table_privilege('platform_manager.account_event_outbox', 'INSERT')
		   AND has_table_privilege('platform_lifecycle.product_trial_revisions','INSERT')
		   AND has_function_privilege('platform_manager.record_free_category(uuid,uuid)','EXECUTE')
		   AND has_function_privilege('platform_manager.apply_catalog_policy(uuid,bigint)','EXECUTE')
		   AND has_function_privilege('platform_manager.adopt_trial_evidence(uuid)','EXECUTE')
		   AND (SELECT bool_and(has_column_privilege('platform_lifecycle.products',field,'UPDATE'))
		        FROM unnest(ARRAY['catalog_version','catalog_policy_version','display_name','line','availability','links','tariff_version','tariff_options','trial_extension_days']) field)
		   AND (SELECT bool_and(
		            has_column_privilege('platform_lifecycle.terms', field, 'INSERT')
		        AND has_column_privilege('platform_lifecycle.terms', field, 'UPDATE'))
		        FROM unnest(ARRAY['valid_until','source','reason','entitlement_version']) AS field)
	`).Scan(&allowed)
	if err != nil || !allowed {
		return errors.New("manager mutation grants are unavailable")
	}
	return nil
}
