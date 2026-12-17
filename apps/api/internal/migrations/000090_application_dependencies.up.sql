-- Application dependencies: "deploy me only after X is ready". A separate table, not
-- a column, because an edge points at one of TWO kinds of target (an application or a
-- managed database), carries a per-edge condition, and has to be walked in both
-- directions (what do I wait for / who waits for me, for the delete dialogs and for
-- cycle detection).
--
-- An edge only ever ORDERS a deploy: the dependent's deploy waits inside its own task
-- and never triggers, restarts or re-runs the target. Both ends are in one project;
-- the handler enforces that (a CHECK cannot span tables).
CREATE TABLE application_dependencies (
    id                        UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    application_id            UUID NOT NULL REFERENCES applications(id) ON DELETE CASCADE,
    depends_on_application_id UUID REFERENCES applications(id) ON DELETE CASCADE,
    depends_on_database_id    UUID REFERENCES databases(id)    ON DELETE CASCADE,
    -- 'ready' for a service application or a database; 'completed' for a job
    -- application (its last run succeeded). Derived by the server, never sent by a
    -- client, and re-derived when the target's run_mode changes.
    condition                 TEXT NOT NULL DEFAULT 'ready' CHECK (condition IN ('ready', 'completed')),
    created_by                UUID REFERENCES users(id) ON DELETE SET NULL,
    created_at                TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CHECK (num_nonnulls(depends_on_application_id, depends_on_database_id) = 1),
    CHECK (depends_on_application_id IS DISTINCT FROM application_id)
);
CREATE UNIQUE INDEX idx_application_dependencies_app_target
    ON application_dependencies(application_id, depends_on_application_id)
    WHERE depends_on_application_id IS NOT NULL;
CREATE UNIQUE INDEX idx_application_dependencies_db_target
    ON application_dependencies(application_id, depends_on_database_id)
    WHERE depends_on_database_id IS NOT NULL;
CREATE INDEX idx_application_dependencies_app
    ON application_dependencies(application_id);
-- Deleting a target walks these (the ON DELETE CASCADE above, and the delete dialogs'
-- "who depends on this").
CREATE INDEX idx_application_dependencies_target_app
    ON application_dependencies(depends_on_application_id)
    WHERE depends_on_application_id IS NOT NULL;
CREATE INDEX idx_application_dependencies_target_db
    ON application_dependencies(depends_on_database_id)
    WHERE depends_on_database_id IS NOT NULL;

-- How long this application's deploy waits for its dependencies. NULL = the default
-- (300s). Its own column and endpoint, not part of UpdateApplication: that statement
-- sets every column it names, so a partial body would wipe it.
ALTER TABLE applications ADD COLUMN dependency_timeout_seconds INTEGER;

-- Run mode: a 'service' runs continuously (every application before this release); a
-- 'job' runs one container to completion on each deploy. Additive with a default, so
-- every existing row is a service and nothing needs backfilling.
ALTER TABLE applications ADD COLUMN run_mode TEXT NOT NULL DEFAULT 'service'
    CHECK (run_mode IN ('service', 'job'));
-- NULL = the default (900s).
ALTER TABLE applications ADD COLUMN job_timeout_seconds INTEGER;
