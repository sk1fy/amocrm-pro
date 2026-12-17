-- Drop only transient pagination snapshots that reference removed event types.
DELETE FROM platform_manager.feed_snapshots s
WHERE EXISTS (SELECT FROM platform_manager.feed_snapshot_items i
              WHERE i.snapshot_id=s.id AND i.source='diagnostic');
DROP VIEW platform_lifecycle.current_disconnect;
ALTER TABLE platform_manager.feed_snapshot_items
    DROP CONSTRAINT feed_snapshot_items_source_check;
ALTER TABLE platform_manager.feed_snapshot_items
    ADD CONSTRAINT feed_snapshot_items_source_check
    CHECK (source IN ('lifecycle','review','account'));

DROP VIEW platform_manager.lifecycle_business_events;
DROP TABLE platform_lifecycle.diagnostics;
ALTER TABLE platform_manager.snapshot_items
    DROP COLUMN last_connected_at;
