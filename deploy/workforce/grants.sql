-- Run as workforce_owner after migration, including after a restore.
BEGIN;
REVOKE ALL ON DATABASE :"DBNAME" FROM PUBLIC;
GRANT CONNECT ON DATABASE :"DBNAME" TO workforce_runtime;
REVOKE CREATE ON SCHEMA public FROM PUBLIC;
GRANT USAGE ON SCHEMA public TO workforce_runtime;

-- Deliberately exclude schema_migrations and future tables.
GRANT SELECT, INSERT, UPDATE ON workforce_products TO workforce_runtime;
GRANT SELECT, INSERT, DELETE ON workforce_commands, workforce_publications, workforce_receipts TO workforce_runtime;
-- Pruning uses FOR UPDATE SKIP LOCKED. Keep the event payload immutable.
GRANT UPDATE (received_at) ON workforce_receipts TO workforce_runtime;
GRANT SELECT, INSERT, UPDATE, DELETE ON workforce_positions, workforce_rounds, workforce_entries TO workforce_runtime;
COMMIT;
