ALTER TABLE platform_lifecycle.episodes ADD COLUMN installer_email text
    CHECK (octet_length(installer_email) BETWEEN 3 AND 320);
GRANT UPDATE (installer_email) ON platform_lifecycle.episodes TO platform_jobs;
