ALTER TABLE platform_company.generations ADD COLUMN retired_at TIMESTAMPTZ;

-- The last cursor issued for a historical snapshot can predate this migration.
-- Start its grace period here when the original switch time is unknown.
UPDATE platform_company.generations g SET retired_at=clock_timestamp()
WHERE NOT EXISTS (SELECT FROM platform_company.source_components c WHERE c.current_generation=g.id);

CREATE FUNCTION platform_company.track_snapshot_retirement() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog AS $$
BEGIN
 UPDATE platform_company.generations SET retired_at=clock_timestamp() WHERE id=OLD.current_generation;
 UPDATE platform_company.generations SET retired_at=NULL WHERE id=NEW.current_generation AND retired_at IS NOT NULL;
 RETURN NULL;
END $$;
REVOKE ALL ON FUNCTION platform_company.track_snapshot_retirement() FROM PUBLIC;
CREATE TRIGGER track_snapshot_retirement AFTER UPDATE OF current_generation ON platform_company.source_components
 FOR EACH ROW WHEN (OLD.current_generation IS DISTINCT FROM NEW.current_generation)
 EXECUTE FUNCTION platform_company.track_snapshot_retirement();

-- Keep a scope's latest publication for the writer's timestamp fence, including
-- after activate_source resets its current_generation to NULL.
CREATE FUNCTION platform_company.snapshot_retention_status()
RETURNS TABLE(generation_id UUID,scope_id UUID,component TEXT,observed_at TIMESTAMPTZ,reason TEXT)
LANGUAGE sql STABLE SET search_path=pg_catalog AS $$
 WITH newest AS (
   SELECT DISTINCT ON (g.scope_id,g.component) g.id
   FROM platform_company.generations g ORDER BY g.scope_id,g.component,g.observed_at DESC
 )
 SELECT g.id,g.scope_id,g.component,g.observed_at,CASE
   WHEN c.current_generation=g.id THEN 'current'
   WHEN c.latest_generation=g.id THEN 'last_confirmation'
   WHEN n.id IS NOT NULL THEN 'publication_watermark'
   WHEN EXISTS (SELECT FROM platform_company.product_workflow_revisions r WHERE r.metadata_generation=g.id) THEN 'workflow_revision'
   WHEN EXISTS (SELECT FROM platform_company.installation_deal_settings_revisions r WHERE r.metadata_generation=g.id) THEN 'deal_settings_revision'
   WHEN g.retired_at IS NULL OR g.retired_at > statement_timestamp()-interval '20 minutes' THEN 'cursor_grace'
   WHEN g.observed_at > statement_timestamp()-interval '7 days' THEN 'recent'
   ELSE 'eligible' END
 FROM platform_company.generations g
 LEFT JOIN platform_company.source_components c ON c.scope_id=g.scope_id AND c.component=g.component
 LEFT JOIN newest n ON n.id=g.id
$$;
REVOKE ALL ON FUNCTION platform_company.snapshot_retention_status() FROM PUBLIC;

-- Each call removes at most one generation. Existing foreign keys also protect
-- against references added concurrently and abort the entire batch on conflict.
CREATE FUNCTION platform_company.prune_snapshot() RETURNS UUID
LANGUAGE plpgsql SET search_path=pg_catalog AS $$
DECLARE target UUID;
BEGIN
 SELECT g.id INTO target FROM platform_company.snapshot_retention_status() s
 JOIN platform_company.generations g ON g.id=s.generation_id WHERE s.reason='eligible'
 ORDER BY s.observed_at,g.id LIMIT 1 FOR UPDATE OF g SKIP LOCKED;
 IF target IS NULL OR NOT EXISTS (
   SELECT FROM platform_company.snapshot_retention_status() s WHERE s.generation_id=target AND s.reason='eligible'
 ) THEN RETURN NULL; END IF;
 DELETE FROM platform_company.contact_company_links WHERE generation_id=target;
 DELETE FROM platform_company.company_account_claims WHERE generation_id=target;
 DELETE FROM platform_company.contact_rows WHERE generation_id=target;
 DELETE FROM platform_company.company_rows WHERE generation_id=target;
 DELETE FROM platform_company.workflow_stages WHERE generation_id=target;
 DELETE FROM platform_company.workflow_pipelines WHERE generation_id=target;
 DELETE FROM platform_company.generations WHERE id=target;
 RETURN target;
END $$;
REVOKE ALL ON FUNCTION platform_company.prune_snapshot() FROM PUBLIC;
