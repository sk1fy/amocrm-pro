-- Publication copy is keyed by immutable product code, never the display name.
-- Codes can be registered before a deployment activates the corresponding product.
CREATE TABLE platform_manager.partner_catalog_copy (
    product_code text PRIMARY KEY CHECK (length(product_code)<=63 AND product_code ~ '^[a-z0-9]+([-_][a-z0-9]+)*$'),
    category text NOT NULL CHECK (length(btrim(category)) BETWEEN 1 AND 100 AND category !~ '[[:cntrl:]]'),
    description text NOT NULL CHECK (length(btrim(description)) BETWEEN 1 AND 512 AND description !~ '[[:cntrl:]]'),
    updated_at timestamptz NOT NULL DEFAULT statement_timestamp()
);
GRANT SELECT ON platform_manager.partner_catalog_copy TO platform_jobs;
-- Source: the corresponding widget i18n/ru.json short_description and the
-- published category taxonomy. Rows alone cannot publish a widget.
INSERT INTO platform_manager.partner_catalog_copy(product_code,category,description) VALUES
('rkrs_compact_fields','Украшения amoCRM','Длинные названия полей видны целиком'),
('rkrs_dynamic_fields','Украшения amoCRM','Группировка, подсветка и подсказки для полей'),
('rkrs_client_avatar','Мессенджеры','Сразу видно, с кем идёт переписка'),
('rkrs_lead_distribution','Распределение сделок','Распределение по графикам сотрудников'),
('rkrs_lead_notasks','Аналитика','Запрет выхода и список карточек без активных задач'),
('rkrs_activity_panel','Аналитика','Учёт времени и задачи сотрудников');

-- Never put these fields inside roster, which is used in manager projections.
-- A previous version writing just roster must invalidate older contact data.
ALTER TABLE platform_manager.account_rosters
    ADD COLUMN admin_contact_evidence uuid,
    ADD COLUMN admin_contacts jsonb CHECK (jsonb_typeof(admin_contacts)='object');
GRANT UPDATE(admin_contact_evidence,admin_contacts) ON platform_manager.account_rosters TO platform_jobs;
