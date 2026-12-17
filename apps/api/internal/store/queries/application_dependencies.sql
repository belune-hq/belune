-- name: ListApplicationDependencies :many
-- One row per edge with the target's name and (for an application target) its run
-- mode, so the API can derive "condition" and show a name without a query per row.
SELECT d.id, d.application_id, d.depends_on_application_id, d.depends_on_database_id,
       d.condition, d.created_at,
       COALESCE(ta.name, td.name)::text AS target_name,
       COALESCE(ta.run_mode, '')::text AS target_run_mode
FROM application_dependencies d
LEFT JOIN applications ta ON ta.id = d.depends_on_application_id
LEFT JOIN databases    td ON td.id = d.depends_on_database_id
WHERE d.application_id = $1
ORDER BY COALESCE(ta.name, td.name), d.created_at;

-- name: ListApplicationDependents :many
-- Who waits on this application. The delete dialog names them so an edge never
-- disappears unseen.
SELECT a.id, a.name
FROM application_dependencies d
JOIN applications a ON a.id = d.application_id
WHERE d.depends_on_application_id = $1
ORDER BY a.name;

-- name: ListDatabaseDependents :many
SELECT a.id, a.name
FROM application_dependencies d
JOIN applications a ON a.id = d.application_id
WHERE d.depends_on_database_id = $1
ORDER BY a.name;

-- name: ListProjectApplicationEdges :many
-- Every application->application edge in a project, for cycle detection. Databases
-- are sinks and cannot be part of a cycle, so they are not returned.
SELECT d.application_id, d.depends_on_application_id
FROM application_dependencies d
JOIN applications a ON a.id = d.application_id
WHERE a.project_id = $1 AND d.depends_on_application_id IS NOT NULL;

-- name: DeleteApplicationDependencies :exec
DELETE FROM application_dependencies WHERE application_id = $1;

-- name: InsertApplicationDependency :one
INSERT INTO application_dependencies
    (application_id, depends_on_application_id, depends_on_database_id, condition, created_by)
VALUES ($1, $2, $3, $4, $5)
RETURNING *;

-- name: SetApplicationDependencyTimeout :exec
UPDATE applications SET dependency_timeout_seconds = $2, updated_at = NOW()
WHERE id = $1;

-- name: RederiveDependencyConditions :exec
-- A target changed run mode: every edge that points at it waits for the right thing
-- from the next deploy on.
UPDATE application_dependencies SET condition = $2
WHERE depends_on_application_id = $1;

-- name: SetApplicationRunMode :exec
UPDATE applications SET run_mode = $2, job_timeout_seconds = $3, updated_at = NOW()
WHERE id = $1;

-- name: ListApplicationDeploymentStates :many
-- The deployments of one application that are still in flight, for the readiness
-- decision. 'pending' counts: a webhook creates every affected application's
-- deployment row before any task runs.
SELECT id, status FROM deployments
WHERE application_id = $1 AND status IN ('pending', 'building', 'deploying');

-- name: GetLatestFinishedDeployment :one
-- The most recent deployment that reached a terminal state.
SELECT * FROM deployments
WHERE application_id = $1 AND status IN ('success', 'failed')
ORDER BY started_at DESC
LIMIT 1;
