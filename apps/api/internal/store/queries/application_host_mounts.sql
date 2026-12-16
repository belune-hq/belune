-- ON DELETE CASCADE removes ROWS only. Nothing in Belune ever deletes or modifies
-- the host directory a row points at.

-- name: CreateApplicationHostMount :one
INSERT INTO application_host_mounts (application_id, host_path, mount_path, read_only, created_by)
VALUES ($1, $2, $3, $4, $5)
RETURNING *;

-- name: GetApplicationHostMount :one
SELECT * FROM application_host_mounts WHERE id = $1;

-- name: ListApplicationHostMounts :many
SELECT * FROM application_host_mounts
WHERE application_id = $1
ORDER BY mount_path;

-- name: DeleteApplicationHostMount :exec
DELETE FROM application_host_mounts WHERE id = $1;
