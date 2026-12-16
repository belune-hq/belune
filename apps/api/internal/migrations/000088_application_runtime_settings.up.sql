-- Per-application container runtime settings (shm size, user, init, stop signal and
-- grace, extra tmpfs, ulimits, extra hosts, working dir). JSONB because the set will
-- grow with compose import; the Go struct in internal/runtimesettings is the schema,
-- and unknown keys are rejected on write.
ALTER TABLE applications ADD COLUMN runtime_settings JSONB NOT NULL DEFAULT '{}'::jsonb;
