DROP TABLE platform_manager.account_license_history;
ALTER TABLE platform_manager.account_amostart_licenses
    DROP COLUMN history_widget_at, DROP COLUMN history_until;
