-- name: ListApplicationPorts :many
SELECT * FROM application_ports
WHERE application_id = $1
ORDER BY protocol, host_port;

-- name: InsertApplicationPort :one
INSERT INTO application_ports (application_id, protocol, host_port, container_port, access, allow_cidrs, created_by)
VALUES ($1, $2, $3, $4, $5, $6, $7)
RETURNING *;

-- name: DeleteApplicationPorts :exec
DELETE FROM application_ports WHERE application_id = $1;

-- name: ListApplicationIDsWithPorts :many
SELECT DISTINCT application_id FROM application_ports;
