ALTER TABLE platform_lifecycle.history
    ADD COLUMN check_id UUID,
    ADD COLUMN received_at TIMESTAMPTZ,
    ADD COLUMN oauth_source TEXT,
    ADD COLUMN hook_reason TEXT,
    ADD CONSTRAINT history_oauth_source_check
        CHECK (oauth_source IS NULL OR oauth_source IN ('state', 'from_widget', 'private_install')),
    ADD CONSTRAINT history_hook_reason_check
        CHECK (hook_reason IS NULL OR hook_reason IN (
            'integration_uninstalled', 'last_admin_user_access_revoked', 'unknown', 'missing'
        ));

ALTER TABLE platform_lifecycle.episodes
    ADD COLUMN oauth_source TEXT,
    ADD COLUMN disconnect_check_id UUID,
    ADD COLUMN disconnect_received_at TIMESTAMPTZ,
    ADD COLUMN disconnect_hook_reason TEXT,
    ADD CONSTRAINT episode_oauth_source_check
        CHECK (oauth_source IS NULL OR oauth_source IN ('state', 'from_widget', 'private_install')),
    ADD CONSTRAINT episode_disconnect_hook_reason_check
        CHECK (disconnect_hook_reason IS NULL OR disconnect_hook_reason IN (
            'integration_uninstalled', 'last_admin_user_access_revoked', 'unknown', 'missing'
        ));

GRANT UPDATE (oauth_source, disconnect_check_id, disconnect_received_at, disconnect_hook_reason)
    ON platform_lifecycle.episodes TO platform_jobs;
