-- Pipe reviewed UTF-8 CSV with a header to psql -X -f scripts/import-partner-catalog.sql.
\set ON_ERROR_STOP on
BEGIN;
CREATE TEMP TABLE incoming_copy (
    product_code text PRIMARY KEY,
    category text NOT NULL,
    description text NOT NULL
) ON COMMIT DROP;
\copy incoming_copy(product_code,category,description) FROM PSTDIN WITH (FORMAT csv, HEADER MATCH)
DO $$
BEGIN
    IF NOT EXISTS (SELECT FROM incoming_copy) OR EXISTS (
        SELECT FROM incoming_copy i LEFT JOIN platform_lifecycle.products p ON p.code=i.product_code
        WHERE p.id IS NULL
    ) THEN
        RAISE EXCEPTION 'Empty input or unknown Platform product code';
    END IF;
END;
$$;
INSERT INTO platform_manager.partner_catalog_copy AS published(product_code,category,description)
SELECT product_code,btrim(category),btrim(description) FROM incoming_copy
ON CONFLICT(product_code) DO UPDATE SET category=excluded.category,description=excluded.description,
    updated_at=statement_timestamp()
WHERE (published.category,published.description) IS DISTINCT FROM (excluded.category,excluded.description);
COMMIT;
