\set ON_ERROR_STOP on
BEGIN;
DO $$
DECLARE scope UUID := gen_random_uuid(); product UUID := gen_random_uuid(); cmd UUID;
 ids UUID[] := ARRAY[]::uuid[]; snapshot UUID; i INTEGER; result UUID;
BEGIN
 INSERT INTO platform_company.source_scopes VALUES(scope,998877,'retention-test');
 INSERT INTO platform_company.source_components(scope_id,component) VALUES(scope,'metadata');
 INSERT INTO platform_lifecycle.products(id,code) VALUES(product,'retention-test');
 FOR i IN 1..6 LOOP
  snapshot := gen_random_uuid();
  ids := array_append(ids,snapshot);
  INSERT INTO platform_company.generations(id,scope_id,component,observed_at,fresh_until,source_state,content_hash,required_fields_state)
   VALUES(snapshot,scope,'metadata',now()-interval '15 days'+i*interval '1 day',now(),'fresh',decode(repeat('aa',32),'hex'),'unknown');
  INSERT INTO platform_company.workflow_pipelines VALUES(snapshot,'metadata',1,'Sales');
  INSERT INTO platform_company.workflow_stages VALUES(snapshot,1,1,'Stage');
  UPDATE platform_company.source_components SET current_generation=snapshot WHERE scope_id=scope;
 END LOOP;
 -- Generations 1..4 are beyond the cursor window; 5 has just retired, 6 is current.
 UPDATE platform_company.generations SET retired_at=now()-interval '1 hour' WHERE id=ANY(ids[1:4]);
 FOR i IN 1..2 LOOP
  cmd := gen_random_uuid();
  INSERT INTO platform_manager.commands(id,subject_id,idempotency_key,kind,expected_version,product_id,body_hash,status,response,etag)
   VALUES(cmd,gen_random_uuid(),gen_random_uuid(),CASE i WHEN 1 THEN 'product.company_workflow.set' ELSE 'installation.deal_settings.set' END,
          1,CASE i WHEN 1 THEN product END,decode(repeat('aa',32),'hex'),200,decode('30','hex'),'v1');
  IF i=1 THEN
   INSERT INTO platform_company.product_workflow_revisions(product_id,revision,scope_id,metadata_generation,pipeline_id,stage_id,command_id,actor_id)
    VALUES(product,1,scope,ids[i],1,1,cmd,gen_random_uuid());
  ELSE
   INSERT INTO platform_company.installation_deal_settings_revisions(scope_id,revision,metadata_generation,pipeline_id,stage_id,command_id,actor_id)
    VALUES(scope,1,ids[i],1,1,cmd,gen_random_uuid());
  END IF;
 END LOOP;
 IF (SELECT array_agg(reason ORDER BY observed_at) FROM platform_company.snapshot_retention_status() WHERE scope_id=scope)
    IS DISTINCT FROM ARRAY['workflow_revision','deal_settings_revision','eligible','eligible','cursor_grace','current'] THEN
  RAISE EXCEPTION 'Unexpected retention report';
 END IF;
 FOR i IN 3..4 LOOP
  SELECT platform_company.prune_snapshot() INTO result;
  IF result IS DISTINCT FROM ids[i] OR EXISTS (SELECT FROM platform_company.workflow_stages WHERE generation_id=result) THEN
   RAISE EXCEPTION 'Invalid batch %',i;
  END IF;
 END LOOP;
 IF platform_company.prune_snapshot() IS NOT NULL THEN RAISE EXCEPTION 'Unexpected additional deletion'; END IF;
 UPDATE platform_company.source_components SET current_generation=NULL WHERE scope_id=scope;
 IF (SELECT reason FROM platform_company.snapshot_retention_status() WHERE generation_id=ids[6]) <> 'publication_watermark' THEN
  RAISE EXCEPTION 'Reactivation watermark lost';
 END IF;
 IF has_function_privilege('platform_jobs','platform_company.prune_snapshot()','EXECUTE') THEN
  RAISE EXCEPTION 'Unexpected runtime maintenance privilege';
 END IF;
END $$;
DO $$
DECLARE scope UUID := gen_random_uuid(); company UUID := gen_random_uuid();
 old_snapshot UUID := gen_random_uuid(); confirmed UUID := gen_random_uuid(); current_id UUID := gen_random_uuid();
BEGIN
 INSERT INTO platform_company.source_scopes VALUES(scope,998878,'clients-retention');
 INSERT INTO platform_company.generations(id,scope_id,component,observed_at,fresh_until,source_state,content_hash,retired_at)
  VALUES(old_snapshot,scope,'clients',now()-interval '12 days',now(),'fresh',decode(repeat('ab',32),'hex'),now()-interval '1 hour'),
        (confirmed,scope,'clients',now()-interval '10 days',now(),'fresh',decode(repeat('cd',32),'hex'),now()-interval '1 hour'),
        (current_id,scope,'clients',now(),now(),'fresh',decode(repeat('ef',32),'hex'),NULL);
 INSERT INTO platform_company.source_components(scope_id,component,current_generation,latest_generation,latest_observed_at,latest_fresh_until,latest_source_state)
  VALUES(scope,'clients',current_id,confirmed,now(),now(),'fresh');
 INSERT INTO platform_company.company_identities VALUES(company,998878,123);
 INSERT INTO platform_company.company_rows VALUES(old_snapshot,'clients',company,123,scope,998878,'Company','unknown');
 INSERT INTO platform_company.company_account_claims VALUES(old_snapshot,company,888);
 INSERT INTO platform_company.contact_rows VALUES(old_snapshot,'clients',456,'Contact');
 INSERT INTO platform_company.contact_company_links VALUES(old_snapshot,456,123,company);
 IF (SELECT reason FROM platform_company.snapshot_retention_status() WHERE generation_id=confirmed) IS DISTINCT FROM 'last_confirmation' THEN
  RAISE EXCEPTION 'Latest confirmation lost';
 END IF;
 BEGIN
  IF platform_company.prune_snapshot() IS DISTINCT FROM old_snapshot THEN RAISE EXCEPTION 'Wrong snapshot'; END IF;
  RAISE EXCEPTION 'Simulated interruption' USING ERRCODE='query_canceled';
 EXCEPTION WHEN query_canceled THEN NULL;
 END;
 IF NOT EXISTS (SELECT FROM platform_company.contact_company_links WHERE generation_id=old_snapshot) THEN
  RAISE EXCEPTION 'Interrupted deletion lost contact links';
 END IF;
 IF platform_company.prune_snapshot() IS DISTINCT FROM old_snapshot OR NOT EXISTS (SELECT FROM platform_company.company_identities WHERE id=company) THEN
  RAISE EXCEPTION 'Retry failed or identity lost';
 END IF;
END $$;
ROLLBACK;
