-- Host paths bound into an application's containers. Deliberately NOT a row kind
-- in application_volumes: every reader of that table treats a row as a Docker
-- volume name (backup, restore, prune, size, scale checks), and one missed branch
-- would tar, restore into, or delete a host directory.
CREATE TABLE application_host_mounts (
    id             UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    application_id UUID NOT NULL REFERENCES applications(id) ON DELETE CASCADE,
    host_path      VARCHAR(500) NOT NULL,
    mount_path     VARCHAR(500) NOT NULL,
    read_only      BOOLEAN NOT NULL DEFAULT TRUE,
    created_by     UUID REFERENCES users(id) ON DELETE SET NULL,
    created_at     TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE UNIQUE INDEX idx_application_host_mounts_app_mount
    ON application_host_mounts(application_id, mount_path);
