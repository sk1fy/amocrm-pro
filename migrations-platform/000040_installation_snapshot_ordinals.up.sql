ALTER TABLE platform_manager.snapshot_items
    ADD COLUMN ordinal INTEGER CHECK (ordinal BETWEEN 1 AND 10000);

CREATE UNIQUE INDEX snapshot_items_ordinal ON platform_manager.snapshot_items (snapshot_id, ordinal);
