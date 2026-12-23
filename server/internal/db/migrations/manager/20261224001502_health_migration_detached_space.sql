-- Finished runs no longer own the purged space, but old Managers still scan target_space_id into a non-null string.
-- Keep the existing RESTRICT foreign key and use a synthetic parent instead of NULL. The parent has no plugin or
-- installation and is therefore not an active extension target. The Manager also repairs terminal NULL rows left by
-- older builds during startup; keeping that data repair out of this migration preserves the expand-only N-1 rules.
INSERT INTO extension_storage_spaces (id, plugin, extension_key, installed_at, state)
VALUES ('health-migration-detached-space', NULL, '', NULL, '{}'::jsonb)
ON CONFLICT (id) DO NOTHING;
