\set ON_ERROR_STOP on
SET lock_timeout = '2s';
SET statement_timeout = '60s';

SELECT s.account_id,s.binding_revision,r.component,r.reason,count(*) AS snapshots
FROM platform_company.snapshot_retention_status() r
JOIN platform_company.source_scopes s ON s.id=r.scope_id
GROUP BY s.account_id,s.binding_revision,r.component,r.reason
ORDER BY s.account_id,s.binding_revision,r.component,r.reason;

-- psql autocommit gives each generation its own transaction.
\if :{?apply_batches}
SELECT :'apply_batches'::integer BETWEEN 1 AND 20 AS valid_batch_count \gset
\if :valid_batch_count
SELECT 'SELECT platform_company.prune_snapshot();'
FROM platform_company.snapshot_retention_status() WHERE reason='eligible'
LIMIT :'apply_batches'::integer
\gexec
\else
DO $$ BEGIN RAISE EXCEPTION 'apply_batches must be between 1 and 20'; END $$;
\endif
\endif
