DROP TRIGGER guard_observation_publication ON platform_company.source_components;
DROP FUNCTION platform_company.guard_observation_publication();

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
 UPDATE platform_company.source_components SET current_generation=NULL,current_job_id=NULL,attempt_state='disabled',attempt_at=NULL,error_code=NULL,next_refresh=NULL WHERE source_components.scope_id=target;
 INSERT INTO platform_company.audit(id,kind,scope_id,epoch,previous_scope,previous_epoch,actor_id)
 VALUES(gen_random_uuid(),'source.activated',target,old_epoch+1,old_scope,old_epoch,actor);
 RETURN QUERY SELECT target,old_epoch+1;
END $$;

ALTER TABLE platform_company.source_components
 DROP COLUMN latest_generation,
 DROP COLUMN latest_observed_at,
 DROP COLUMN latest_fresh_until,
 DROP COLUMN latest_source_state;
