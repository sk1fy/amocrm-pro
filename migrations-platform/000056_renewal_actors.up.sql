-- Only the author of a manual renewal is needed for the manager timeline.
CREATE VIEW platform_manager.renewal_actors AS
SELECT id AS event_id, actor_id
FROM platform_manager.account_change_events
WHERE kind = 'access_renewed';
GRANT SELECT ON platform_manager.renewal_actors TO platform_jobs;
