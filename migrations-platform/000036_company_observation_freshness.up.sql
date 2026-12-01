-- Successful observations may refresh an immutable generation without copying its rows.
-- The generation marker allows mixed-version workers to advance current_generation:
-- readers ignore these fields until a new worker observes that generation.
ALTER TABLE platform_company.source_components
 ADD COLUMN latest_generation UUID,
 ADD COLUMN latest_observed_at TIMESTAMPTZ,
 ADD COLUMN latest_fresh_until TIMESTAMPTZ,
 ADD COLUMN latest_source_state TEXT,
 ADD CONSTRAINT source_components_latest_observation_shape CHECK (
   num_nonnulls(latest_generation,latest_observed_at,latest_fresh_until,latest_source_state) IN (0,4)
   AND (latest_source_state IS NULL OR latest_source_state IN ('fresh','stale'))),
 ADD CONSTRAINT source_components_latest_generation_fk
   FOREIGN KEY(latest_generation,scope_id,component)
   REFERENCES platform_company.generations(id,scope_id,component);

UPDATE platform_company.source_components c
 SET latest_generation=g.id,latest_observed_at=g.observed_at,
     latest_fresh_until=g.fresh_until,latest_source_state=g.source_state
 FROM platform_company.generations g
 WHERE g.id=c.current_generation AND g.scope_id=c.scope_id AND g.component=c.component;

GRANT UPDATE(latest_generation,latest_observed_at,latest_fresh_until,latest_source_state)
 ON platform_company.source_components TO platform_jobs;

-- A pre-v36 worker only checks generation timestamps. Fence its late pointer
-- update against confirmations that deliberately did not create a generation.
-- Rejecting the update aborts that publication transaction, including its rows.
CREATE FUNCTION platform_company.guard_observation_publication() RETURNS TRIGGER
LANGUAGE plpgsql SET search_path=pg_catalog AS $$
DECLARE watermark TIMESTAMPTZ; watermark_hash BYTEA;
        candidate_at TIMESTAMPTZ; candidate_hash BYTEA;
BEGIN
 IF NEW.current_generation IS NULL OR NEW.current_generation IS NOT DISTINCT FROM OLD.current_generation THEN
  RETURN NEW;
 END IF;
 SELECT g.observed_at,g.content_hash INTO watermark,watermark_hash
 FROM platform_company.generations g WHERE g.id=OLD.current_generation;
 IF OLD.latest_observed_at IS NOT NULL AND (watermark IS NULL OR OLD.latest_observed_at>watermark) THEN
  watermark:=OLD.latest_observed_at;
  SELECT g.content_hash INTO watermark_hash FROM platform_company.generations g WHERE g.id=OLD.latest_generation;
 END IF;
 SELECT g.observed_at,g.content_hash INTO candidate_at,candidate_hash
 FROM platform_company.generations g WHERE g.id=NEW.current_generation;
 IF candidate_at<watermark OR (candidate_at=watermark AND candidate_hash IS DISTINCT FROM watermark_hash) THEN
  RAISE EXCEPTION 'company observation publication conflicts with latest observation' USING ERRCODE='serialization_failure';
 END IF;
 RETURN NEW;
END $$;
REVOKE ALL ON FUNCTION platform_company.guard_observation_publication() FROM PUBLIC;
CREATE TRIGGER guard_observation_publication BEFORE UPDATE OF current_generation
 ON platform_company.source_components FOR EACH ROW
 EXECUTE FUNCTION platform_company.guard_observation_publication();

CREATE OR REPLACE FUNCTION platform_company.activate_source(expected_scope UUID, expected_epoch BIGINT, account BIGINT, binding TEXT, actor UUID)
RETURNS TABLE(scope_id UUID, epoch BIGINT)
LANGUAGE plpgsql SET search_path=pg_catalog AS $$
DECLARE old_scope UUID; old_epoch BIGINT; target UUID;
BEGIN
 PERFORM pg_advisory_xact_lock(1579107215,12);
 SELECT c.scope_id,c.epoch INTO STRICT old_scope,old_epoch FROM platform_company.source_control c FOR UPDATE;
 IF old_scope IS DISTINCT FROM expected_scope OR old_epoch IS DISTINCT FROM expected_epoch THEN
  RAISE EXCEPTION 'source activation conflict' USING ERRCODE='serialization_failure';
 END IF;
 INSERT INTO platform_company.source_scopes VALUES(gen_random_uuid(),account,binding) ON CONFLICT(account_id,binding_revision) DO NOTHING;
 SELECT s.id INTO STRICT target FROM platform_company.source_scopes s WHERE s.account_id=account AND s.binding_revision=binding;
 INSERT INTO platform_company.source_components(scope_id,component) VALUES(target,'clients'),(target,'metadata') ON CONFLICT DO NOTHING;
 UPDATE platform_company.source_control SET scope_id=target,epoch=old_epoch+1,retry_not_before=NULL;
 UPDATE platform_company.source_components SET current_generation=NULL,current_job_id=NULL,latest_generation=NULL,latest_observed_at=NULL,latest_fresh_until=NULL,latest_source_state=NULL,attempt_state='disabled',attempt_at=NULL,error_code=NULL,next_refresh=NULL WHERE source_components.scope_id=target;
 INSERT INTO platform_company.audit(id,kind,scope_id,epoch,previous_scope,previous_epoch,actor_id)
 VALUES(gen_random_uuid(),'source.activated',target,old_epoch+1,old_scope,old_epoch,actor);
 RETURN QUERY SELECT target,old_epoch+1;
END $$;
