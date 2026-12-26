-- name: GetApplicationNetworkAlias :one
SELECT alias FROM project_network_aliases WHERE application_id = $1;

-- name: GetDatabaseNetworkAlias :one
SELECT alias FROM project_network_aliases WHERE database_id = $1;

-- Every alias in a project with the name of what holds it.
-- Whether any project's alias of this name is an application's.
-- name: FindNetworkAliasOwnerKind :one
SELECT (application_id IS NOT NULL)::bool AS is_application
FROM project_network_aliases WHERE alias = $1 LIMIT 1;

-- name: ListProjectNetworkAliases :many
SELECT n.alias, n.application_id, n.database_id,
       COALESCE(a.name, d.name, '')::text AS holder_name
FROM project_network_aliases n
LEFT JOIN applications a ON a.id = n.application_id
LEFT JOIN databases d ON d.id = n.database_id
WHERE n.project_id = $1
ORDER BY n.alias;

-- name: SetApplicationNetworkAlias :exec
INSERT INTO project_network_aliases (project_id, alias, application_id)
VALUES ($1, $2, $3)
ON CONFLICT (application_id) DO UPDATE SET alias = EXCLUDED.alias, project_id = EXCLUDED.project_id;

-- name: SetDatabaseNetworkAlias :exec
INSERT INTO project_network_aliases (project_id, alias, database_id)
VALUES ($1, $2, $3)
ON CONFLICT (database_id) DO UPDATE SET alias = EXCLUDED.alias, project_id = EXCLUDED.project_id;

-- name: DeleteApplicationNetworkAlias :exec
DELETE FROM project_network_aliases WHERE application_id = $1;

-- name: DeleteDatabaseNetworkAlias :exec
DELETE FROM project_network_aliases WHERE database_id = $1;

-- Every address stored in the database that Belune itself connects to. An alias
-- may not equal a bare host among them. Notification channels are encrypted and
-- read separately.
-- name: ListStoredDialedURLs :many
SELECT endpoint::text AS url FROM backup_destinations
UNION SELECT base_url::text FROM git_provider_configs
UNION SELECT base_url::text FROM git_integrations
UNION SELECT registry_host::text FROM registry_credentials
UNION SELECT value::text FROM settings WHERE key = 'smtp_host'
UNION SELECT source_repo::text FROM applications WHERE source_repo IS NOT NULL;

-- name: ListProjectNetworks :many
SELECT id, slug FROM projects;
