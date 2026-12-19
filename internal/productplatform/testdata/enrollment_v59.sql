SELECT a.account_id,part.component
 FROM platform_manager.visible_accounts a CROSS JOIN (VALUES ('installations'),('license'),('users'),('amo_market')) AS part(component)
 LEFT JOIN platform_manager.account_refresh_slots s ON s.account_id=a.account_id AND s.component=part.component
 LEFT JOIN platform_jobs.jobs j ON j.id=s.job_id
 LEFT JOIN LATERAL (SELECT CASE WHEN NOT m.observation_only THEN m.installation_id END AS installation_id,m.generation,m.authorization_sequence FROM platform_manager.account_read_sources m
     WHERE m.account_id=a.account_id AND (part.component<>'amo_market' OR NOT m.observation_only) ORDER BY m.installation_id LIMIT 1) src ON true
 LEFT JOIN platform_manager.account_refresh_exclusions x ON x.account_id=a.account_id
 WHERE NOT COALESCE(x.technical,false)
 AND (part.component NOT IN ('license','users') OR NOT COALESCE(x.manual_block,false))
 AND (part.component<>'installations' OR $2)
 AND (part.component<>'amo_market' OR ((a.amo_account_id=ANY($3::bigint[]) OR $4)
     AND (NOT $5 OR EXISTS(SELECT FROM platform_manager.account_identities ai WHERE ai.account_id=a.account_id AND ai.current_domain LIKE '%.amocrm.ru'))
     AND src.installation_id IS NOT NULL
     AND NOT COALESCE(x.manual_block,false)
     AND EXISTS(SELECT FROM platform_manager.amo_market_settings WHERE enabled)))
 AND (part.component='installations' OR NOT $2 OR src.installation_id IS NOT NULL OR EXISTS(
      SELECT FROM platform_manager.account_refresh_slots done JOIN platform_jobs.jobs dj ON dj.id=done.job_id
      WHERE done.account_id=a.account_id AND done.component='installations'
        AND done.attempted_at IS NOT NULL AND done.next_check_at>statement_timestamp() AND dj.status IN ('succeeded','dead')))
 AND (j.id IS NULL OR j.status IN ('succeeded','dead'))
 AND (s.next_check_at IS NULL OR s.next_check_at<=statement_timestamp()
     OR (part.component<>'installations' AND src.installation_id IS NOT NULL
         AND NOT COALESCE(x.manual_block,false)
         AND (s.seed_installation_id,s.seed_generation,s.seed_authorization_sequence)
                IS DISTINCT FROM (src.installation_id,src.generation,src.authorization_sequence)))
 ORDER BY s.next_check_at NULLS FIRST,a.account_id,part.component LIMIT $1
