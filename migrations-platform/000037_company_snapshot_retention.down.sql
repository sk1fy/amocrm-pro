DROP FUNCTION platform_company.prune_snapshot();
DROP FUNCTION platform_company.snapshot_retention_status();
DROP TRIGGER track_snapshot_retirement ON platform_company.source_components;
DROP FUNCTION platform_company.track_snapshot_retirement();
ALTER TABLE platform_company.generations DROP COLUMN retired_at;
