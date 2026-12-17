REVOKE UPDATE (oauth_source, disconnect_check_id, disconnect_received_at, disconnect_hook_reason)
    ON platform_lifecycle.episodes FROM platform_jobs;

ALTER TABLE platform_lifecycle.episodes
    DROP CONSTRAINT episode_disconnect_hook_reason_check,
    DROP CONSTRAINT episode_oauth_source_check,
    DROP COLUMN disconnect_hook_reason,
    DROP COLUMN disconnect_received_at,
    DROP COLUMN disconnect_check_id,
    DROP COLUMN oauth_source;

ALTER TABLE platform_lifecycle.history
    DROP CONSTRAINT history_hook_reason_check,
    DROP CONSTRAINT history_oauth_source_check,
    DROP COLUMN hook_reason,
    DROP COLUMN oauth_source,
    DROP COLUMN received_at,
    DROP COLUMN check_id;
