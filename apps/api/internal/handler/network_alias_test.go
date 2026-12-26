package handler_test

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/belune-hq/belune/internal/testutil"
)

func (f depsFixture) aliasPath(kind, id string) string {
	return "/api/projects/" + f.projectID + "/" + kind + "/" + id + "/network-alias"
}

func (f depsFixture) setAlias(t *testing.T, kind, id string, alias any) (int, map[string]any) {
	t.Helper()
	resp := env.DoRequest(t, "PUT", f.aliasPath(kind, id), map[string]any{"alias": alias}, testutil.AuthHeader(f.member))
	code := resp.StatusCode
	return code, readJSONClose(t, resp)
}

func (f depsFixture) database(t *testing.T, name string) string {
	t.Helper()
	resp := env.DoRequest(t, "POST", "/api/projects/"+f.projectID+"/databases",
		map[string]any{"name": name, "type": "postgres", "version": "17"}, testutil.AuthHeader(f.member))
	code := resp.StatusCode
	body := readJSONClose(t, resp)
	require.Equal(t, http.StatusAccepted, code, "%v", body)
	return extractID(body["id"])
}

func resetAliasMock(t *testing.T) {
	t.Helper()
	env.Runtime.SetAliasCalls, env.Runtime.AliasHolders = nil, nil
	t.Cleanup(func() {
		env.Runtime.SetAliasCalls, env.Runtime.AliasHolders, env.Runtime.DaemonAPIVersion_ = nil, nil, ""
	})
}

func TestNetworkAlias_UniqueAcrossApplicationsAndDatabases(t *testing.T) {
	f := newDepsFixture(t)
	resetAliasMock(t)
	first, second, db := f.app(t, "first"), f.app(t, "second"), f.database(t, "main")

	code, body := f.setAlias(t, "applications", first, "db")
	require.Equal(t, http.StatusOK, code, "%v", body)
	assert.Equal(t, "db", body["alias"])
	assert.Equal(t, true, body["supported"])
	// Setting it again on its holder is not a clash.
	code, body = f.setAlias(t, "applications", first, "db")
	require.Equal(t, http.StatusOK, code, "%v", body)

	for kind, id := range map[string]string{"applications": second, "databases": db} {
		code, body = f.setAlias(t, kind, id, "db")
		assert.Equal(t, http.StatusConflict, code, "%s: %v", kind, body)
		assert.Contains(t, body["error"], "the application first", kind)
	}

	code, body = f.setAlias(t, "applications", first, nil)
	require.Equal(t, http.StatusOK, code, "%v", body)
	assert.Nil(t, body["alias"])
	env.Runtime.SetAliasCalls = nil
	code, body = f.setAlias(t, "databases", db, "db")
	require.Equal(t, http.StatusOK, code, "%v", body)
	require.Len(t, env.Runtime.SetAliasCalls, 1)
	assert.Contains(t, env.Runtime.SetAliasCalls[0], " belune-deps db")
}

func TestNetworkAlias_Refusals(t *testing.T) {
	f := newDepsFixture(t)
	resetAliasMock(t)
	app := f.app(t, "web")

	for _, alias := range []any{"web-0a1b2c3d", "a.b", "localhost", ""} {
		code, body := f.setAlias(t, "applications", app, alias)
		assert.Equal(t, http.StatusBadRequest, code, "%v: %v", alias, body)
	}

	// A bare host Belune dials is reserved. Running a container by that name on
	// Belune's own network changes nothing: with it down, the alias would answer.
	_, err := env.Pool.Exec(context.Background(), `UPDATE applications SET source_repo = 'http://gitea:3000/a/b.git' WHERE id = $1`, app)
	require.NoError(t, err)
	code, body := f.setAlias(t, "applications", app, "gitea")
	assert.Equal(t, http.StatusBadRequest, code, "%v", body)
	assert.Contains(t, body["error"], "Belune itself connects to")

	env.Runtime.DaemonAPIVersion_ = "1.47"
	code, body = f.setAlias(t, "applications", app, "api")
	assert.Equal(t, http.StatusBadRequest, code, "%v", body)
	assert.Contains(t, body["error"], "Docker 28")
	code, body = f.setAlias(t, "applications", app, nil)
	assert.Equal(t, http.StatusOK, code, "clearing works on any Docker: %v", body)
	assert.Equal(t, false, body["supported"])
}

func TestNetworkAlias_NetworkChildHasNone(t *testing.T) {
	f := newDepsFixture(t)
	resetAliasMock(t)
	parent, child := f.app(t, "vpn"), f.app(t, "torrent")
	parentPath := "/api/projects/" + f.projectID + "/applications/" + child + "/network-parent"

	code, body := f.setAlias(t, "applications", child, "dl")
	require.Equal(t, http.StatusOK, code, "%v", body)
	resp := env.DoRequest(t, "PUT", parentPath, map[string]any{"parent_application_id": parent}, testutil.AuthHeader(f.member))
	assert.Equal(t, http.StatusBadRequest, resp.StatusCode)
	assert.Contains(t, readJSONClose(t, resp)["error"], "network alias `dl`")

	f.setAlias(t, "applications", child, nil)
	resp = env.DoRequest(t, "PUT", parentPath, map[string]any{"parent_application_id": parent}, testutil.AuthHeader(f.member))
	require.Equal(t, http.StatusOK, resp.StatusCode, "%v", readJSONClose(t, resp))
	code, body = f.setAlias(t, "applications", child, "dl")
	assert.Equal(t, http.StatusBadRequest, code, "%v", body)
}

func TestProcessType_ExecForm(t *testing.T) {
	f := newDepsFixture(t)
	app := f.app(t, "web")
	base := "/api/projects/" + f.projectID + "/applications/" + app + "/process-types"
	do := func(method, path string, payload any) (int, map[string]any) {
		resp := env.DoRequest(t, method, path, payload, testutil.AuthHeader(f.member))
		code := resp.StatusCode
		return code, readJSONClose(t, resp)
	}
	stored := func(name string) (entrypoint, args []string) {
		require.NoError(t, env.Pool.QueryRow(context.Background(),
			`SELECT exec_entrypoint, exec_args FROM application_process_types WHERE application_id = $1 AND name = $2`, app, name).Scan(&entrypoint, &args))
		return entrypoint, args
	}

	code, body := do("POST", base, map[string]any{"name": "both", "command": "run", "exec_args": []string{"run"}})
	assert.Equal(t, http.StatusBadRequest, code)
	assert.Contains(t, body["error"], "`command`")
	assert.Contains(t, body["error"], "`exec_args`")

	code, body = do("POST", base, map[string]any{"name": "worker", "exec_entrypoint": []string{}, "exec_args": []string{"a", "b c"}})
	require.Equal(t, http.StatusCreated, code, "%v", body)
	id := body["id"].(string)
	// NULL and an empty array stay different all the way through pgx and sqlc.
	entrypoint, args := stored("worker")
	assert.Equal(t, []string{}, entrypoint)
	assert.Equal(t, []string{"a", "b c"}, args)
	entrypoint, args = stored("web")
	assert.Nil(t, entrypoint)
	assert.Nil(t, args)

	// An omitted field keeps its value; null returns to the image's.
	code, body = do("PUT", base+"/"+id, map[string]any{"replicas": 2})
	require.Equal(t, http.StatusOK, code, "%v", body)
	assert.Equal(t, []any{}, body["exec_entrypoint"])
	assert.Equal(t, []any{"a", "b c"}, body["exec_args"])
	code, body = do("PUT", base+"/"+id, map[string]any{"command": "run"})
	assert.Equal(t, http.StatusBadRequest, code, "%v", body)
	code, body = do("PUT", base+"/"+id, map[string]any{"command": "run", "exec_entrypoint": nil, "exec_args": nil})
	require.Equal(t, http.StatusOK, code, "%v", body)
	assert.Nil(t, body["exec_entrypoint"])
	entrypoint, args = stored("worker")
	assert.Nil(t, entrypoint)
	assert.Nil(t, args)

	code, body = do("PUT", base+"/"+id, map[string]any{"command": "", "exec_entrypoint": []string{""}})
	assert.Equal(t, http.StatusBadRequest, code, "%v", body)
}

// A setting can name the SMTP server too, and a token that only deploys cannot
// change an alias.
func TestNetworkAlias_SMTPSettingAndTokenScope(t *testing.T) {
	f := newDepsFixture(t)
	resetAliasMock(t)
	app, db := f.app(t, "web"), f.database(t, "main")

	_, err := env.Pool.Exec(context.Background(), `INSERT INTO settings (key, value) VALUES ('smtp_host', 'mailer')
		ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value`)
	require.NoError(t, err)
	code, body := f.setAlias(t, "applications", app, "mailer")
	assert.Equal(t, http.StatusBadRequest, code, "%v", body)

	resp := env.DoRequest(t, "POST", "/api/tokens", map[string]any{
		"name": "ci", "scopes": []string{"read", "deploy"},
	}, testutil.AuthHeader(f.member))
	require.Equal(t, http.StatusCreated, resp.StatusCode)
	token := readJSONClose(t, resp)["token"].(string)
	for _, path := range []string{f.aliasPath("databases", db), f.aliasPath("applications", app)} {
		resp = env.DoRequest(t, "PUT", path, map[string]any{"alias": "db"}, testutil.AuthHeader(token))
		assert.Equal(t, http.StatusForbidden, resp.StatusCode, path)
		require.NoError(t, resp.Body.Close())
	}
}

// Every bundled name a standard install dials is reserved.
func TestNetworkAlias_BundledNamesAreReserved(t *testing.T) {
	f := newDepsFixture(t)
	resetAliasMock(t)
	app := f.app(t, "web")
	saved := *env.Config
	t.Cleanup(func() { *env.Config = saved })
	env.Config.DatabaseURL = "postgres://u:p@postgres:5432/belune"
	env.Config.RedisURL = "redis://redis:6379"
	env.Config.CaddyAdminURL = "unix:///run/caddy-admin/admin.sock"
	env.Config.CaddyTLSProbeAddr = "caddy:443"
	env.Config.DashboardUpstream = "belune:8080"
	t.Setenv("BUILDKIT_HOST", "tcp://buildkit:1234")

	for _, name := range []string{"postgres", "redis", "buildkit", "caddy", "crowdsec", "belune"} {
		code, body := f.setAlias(t, "applications", app, name)
		assert.Equal(t, http.StatusBadRequest, code, "%s: %v", name, body)
	}
}

// An address stored after an alias must not have Belune dial the alias. A row
// that already held the name stays editable.
func TestNetworkAlias_LaterAddressIsRefused(t *testing.T) {
	f := newDepsFixture(t)
	resetAliasMock(t)
	app := f.app(t, "web")
	admin := testutil.AuthHeader(f.admin)
	code, body := f.setAlias(t, "applications", app, "minio")
	require.Equal(t, http.StatusOK, code, "%v", body)

	call := func(method, path string, payload map[string]any) (int, map[string]any) {
		resp := env.DoRequest(t, method, path, payload, admin)
		status := resp.StatusCode
		return status, readJSONClose(t, resp)
	}
	destinations := "/api/projects/" + f.projectID + "/backup-destinations"
	destination := func(name, endpoint string) map[string]any {
		return map[string]any{"name": name, "provider": "s3", "endpoint": endpoint, "bucket": "b",
			"access_key": "a", "secret_key": "s"}
	}
	refused := func(method, path string, payload map[string]any) {
		status, body := call(method, path, payload)
		assert.Equal(t, http.StatusBadRequest, status, "%s %s: %v", method, path, body)
		assert.Contains(t, body["error"], "an application's network alias", "%s %s", method, path)
	}

	refused("POST", destinations, destination("one", "minio:9000"))
	refused("POST", "/api/notification-channels", map[string]any{"name": "hook", "type": "webhook",
		"events": []string{}, "config": map[string]any{"url": "http://minio/hook"}})
	refused("POST", "/api/settings/registries", map[string]any{"registry_host": "minio:5000", "username": "u", "password": "p"})
	refused("PUT", "/api/settings/smtp", map[string]any{"host": "minio", "port": 25, "tls_mode": "none"})
	refused("PUT", "/api/git/providers", map[string]any{"provider": "gitea", "base_url": "http://minio:3000", "client_id": "c"})
	refused("GET", "/api/git/integrations/connect?provider=gitea&base_url=http://minio:3000", nil)
	// The test endpoints dial too, some with a stored secret.
	refused("POST", "/api/settings/smtp/test", map[string]any{"host": "minio", "port": 25, "tls_mode": "none", "to": "a@b.co"})
	refused("POST", "/api/notification-channels/test", map[string]any{"type": "webhook", "config": map[string]any{"url": "http://minio/hook"}})
	refused("POST", destinations+"/test", destination("t", "minio:9000"))
	refused("PUT", "/api/backups/remote", map[string]any{"enabled": true, "endpoint": "minio:9000", "bucket": "b"})
	refused("POST", "/api/backups/remote/test", map[string]any{"endpoint": "minio:9000", "bucket": "b"})
	// Field names are matched as the senders decode them: ignoring case.
	refused("POST", "/api/notification-channels", map[string]any{"name": "mail", "type": "email",
		"events": []string{}, "config": map[string]any{"HOST": "minio", "Port": 25, "from": "a@b.co", "to": []string{"c@d.co"}}})

	status, created := call("POST", destinations, destination("two", "http://garage:3900"))
	require.Equal(t, http.StatusCreated, status, "%v", created)
	path := destinations + "/" + extractID(created["id"])
	refused("PUT", path, destination("two", "minio:9000"))
	// An old row that already dials the name can still be edited.
	_, err := env.Pool.Exec(context.Background(), `UPDATE backup_destinations SET endpoint = 'minio:9000' WHERE id = $1`, extractID(created["id"]))
	require.NoError(t, err)
	status, body = call("PUT", path, destination("renamed", "minio:9000"))
	assert.Equal(t, http.StatusOK, status, "%v", body)
}

// A member cannot reserve a name for the whole install through source_repo.
func TestNetworkAlias_SourceRepoBareHost(t *testing.T) {
	f := newDepsFixture(t)
	create := func(repo string) (int, map[string]any) {
		resp := env.DoRequest(t, "POST", "/api/projects/"+f.projectID+"/applications", map[string]any{
			"name": "r" + strconv.Itoa(len(repo)), "type": "git", "build_type": "dockerfile", "source_repo": repo,
		}, testutil.AuthHeader(f.member))
		status := resp.StatusCode
		return status, readJSONClose(t, resp)
	}
	status, body := create("http://db/a/b.git")
	assert.Equal(t, http.StatusBadRequest, status, "%v", body)
	assert.Contains(t, body["error"], "the application's slug")
	status, app := create("http://proj-gitea-0a1b2c3d:3000/a/b.git")
	require.Equal(t, http.StatusCreated, status, "%v", app)

	path := "/api/projects/" + f.projectID + "/applications/" + extractID(app["id"])
	edit := func(repo string) int {
		resp := env.DoRequest(t, "PUT", path, map[string]any{"name": "gitea", "source_repo": repo}, testutil.AuthHeader(f.member))
		require.NoError(t, resp.Body.Close())
		return resp.StatusCode
	}
	assert.Equal(t, http.StatusBadRequest, edit("http://db/a/b.git"))
	_, err := env.Pool.Exec(context.Background(), `UPDATE applications SET source_repo = 'http://oldgit/a/b.git' WHERE id = $1`, extractID(app["id"]))
	require.NoError(t, err)
	assert.Equal(t, http.StatusOK, edit("http://oldgit/a/b.git"), "a stored bare host stays")
}

// A change reaches the running containers at once, and a name one of them still
// carries is not free.
func TestNetworkAlias_ApplicationAppliesImmediately(t *testing.T) {
	f := newDepsFixture(t)
	resetAliasMock(t)
	app, other := f.app(t, "web"), f.app(t, "other")
	ctx := context.Background()
	_, err := env.Pool.Exec(ctx, `INSERT INTO application_instances (application_id, process_type_id, idx, container_name, status)
		SELECT $1, id, i, 'web-' || i, 'running' FROM application_process_types, generate_series(1, 2) i
		WHERE application_id = $1 AND routable`, app)
	require.NoError(t, err)

	code, body := f.setAlias(t, "applications", app, "api")
	require.Equal(t, http.StatusOK, code, "%v", body)
	var slug string
	require.NoError(t, env.Pool.QueryRow(ctx, `SELECT slug FROM applications WHERE id = $1`, app).Scan(&slug))
	for _, replica := range []string{"web-1", "web-2"} {
		assert.Contains(t, env.Runtime.SetAliasCalls, replica+" belune-deps "+slug+",api", "every replica, slug kept")
	}

	// A re-attach that did not happen: a stray container still answers to "api".
	env.Runtime.AliasHolders = map[string][]string{"api": {"web-1", "web-stray"}}
	env.Runtime.SetAliasCalls = nil
	code, body = f.setAlias(t, "applications", app, "v2")
	require.Equal(t, http.StatusOK, code, "%v", body)
	assert.Contains(t, env.Runtime.SetAliasCalls, "web-stray belune-deps "+slug+",v2", "found by the old name")
	code, body = f.setAlias(t, "applications", other, "api")
	assert.Equal(t, http.StatusConflict, code, "%v", body)
	assert.Contains(t, body["error"], "still answered by the container")

	// Nor may Belune start dialing it.
	resp := env.DoRequest(t, "POST", "/api/settings/registries",
		map[string]any{"registry_host": "api:5000", "username": "u", "password": "p"}, testutil.AuthHeader(f.admin))
	assert.Equal(t, http.StatusBadRequest, resp.StatusCode)
	assert.Contains(t, readJSONClose(t, resp)["error"], "still answered")

	env.Runtime.AliasHolders = nil
	code, body = f.setAlias(t, "applications", other, "api")
	assert.Equal(t, http.StatusOK, code, "%v", body)

	env.Runtime.SetAliasCalls = nil
	code, body = f.setAlias(t, "applications", app, nil)
	require.Equal(t, http.StatusOK, code, "%v", body)
	assert.Contains(t, env.Runtime.SetAliasCalls, "web-1 belune-deps "+slug, "clearing keeps the slug")
}

// The platform's remote backup storage is dialed with the database dump.
func TestNetworkAlias_RemoteBackupEndpointIsReserved(t *testing.T) {
	f := newDepsFixture(t)
	resetAliasMock(t)
	app := f.app(t, "web")
	saved := *env.Config
	t.Cleanup(func() { *env.Config = saved })
	env.Config.BackupRemoteConfigPath, env.Config.BackupS3Endpoint = "", "http://garage:3900"
	code, body := f.setAlias(t, "applications", app, "garage")
	assert.Equal(t, http.StatusBadRequest, code, "%v", body)

	// Still reserved while a saved config overrides it: blanking that returns to it.
	env.Config.BackupRemoteConfigPath = filepath.Join(t.TempDir(), "remote.env")
	require.NoError(t, os.WriteFile(env.Config.BackupRemoteConfigPath, []byte("BACKUP_S3_ENDPOINT=https://s3.example.com\n"), 0o600))
	code, body = f.setAlias(t, "applications", app, "garage")
	assert.Equal(t, http.StatusBadRequest, code, "%v", body)
}

// Every source of an address Belune dials, one bare host at a time. A new source
// belongs in this table.
func TestNetworkAlias_EveryDialedSourceIsReserved(t *testing.T) {
	f := newDepsFixture(t)
	resetAliasMock(t)
	app := f.app(t, "web")
	ctx := context.Background()
	var userID string
	require.NoError(t, env.Pool.QueryRow(ctx, `SELECT id FROM users LIMIT 1`).Scan(&userID))
	saved := *env.Config
	t.Cleanup(func() { *env.Config = saved })
	exec := func(t *testing.T, sql string, args ...any) {
		t.Helper()
		_, err := env.Pool.Exec(ctx, sql, args...)
		require.NoError(t, err)
	}
	config := func(set func()) func(*testing.T) {
		return func(*testing.T) { set() }
	}
	environ := func(name, value string) func(*testing.T) {
		return func(t *testing.T) { t.Setenv(name, value) }
	}
	c := env.Config

	sources := map[string]func(*testing.T){
		"database-url": config(func() { c.DatabaseURL = "postgres://u:p@zzhost:5432/x" }),
		"redis-url":    config(func() { c.RedisURL = "redis://zzhost:6379" }),
		"caddy-admin":  config(func() { c.CaddyAdminURL = "http://zzhost:2019" }),
		"tls-probe":    config(func() { c.CaddyTLSProbeAddr = "zzhost:443" }),
		"dashboard":    config(func() { c.DashboardUpstream = "zzhost:8080" }),
		"otlp":         config(func() { c.OTLPEndpoint = "http://zzhost:4318" }),
		"smtp-env":     config(func() { c.SMTPHost = "zzhost" }),
		"public-url":   config(func() { c.PublicBaseURL = "http://zzhost" }),
		"webhook-url":  config(func() { c.WebhookPublicURL = "http://zzhost" }),
		"backup-env":   config(func() { c.BackupS3Endpoint = "zzhost:9000" }),
		"buildkit":     environ("BUILDKIT_HOST", "tcp://zzhost:1234"),
		"docker-host":  environ("DOCKER_HOST", "tcp://zzhost:2375"),
		"http-proxy":   environ("HTTP_PROXY", "http://zzhost:3128"),
		"https-proxy":  environ("https_proxy", "http://zzhost:3128"),
		"backup-saved": func(t *testing.T) {
			c.BackupRemoteConfigPath = filepath.Join(t.TempDir(), "remote.env")
			require.NoError(t, os.WriteFile(c.BackupRemoteConfigPath, []byte("BACKUP_S3_ENDPOINT=http://zzhost:3900\n"), 0o600))
		},
		"destination": func(t *testing.T) {
			exec(t, `INSERT INTO backup_destinations (project_id, name, provider, endpoint, bucket, credentials_encrypted)
				VALUES ($1, 'd', 's3', 'zzhost:9000', 'b', '')`, f.projectID)
		},
		"provider-config": func(t *testing.T) {
			exec(t, `INSERT INTO git_provider_configs (provider, base_url) VALUES ('gitea', 'http://zzhost:3000')`)
		},
		"integration": func(t *testing.T) {
			exec(t, `INSERT INTO git_integrations (provider, base_url, config_encrypted, created_by)
				VALUES ('gitea', 'http://zzhost:3000', '', $1)`, userID)
		},
		"registry": func(t *testing.T) {
			exec(t, `INSERT INTO registry_credentials (registry_host, username, password_encrypted) VALUES ('zzhost:5000', 'u', '')`)
		},
		"smtp-setting": func(t *testing.T) {
			exec(t, `INSERT INTO settings (key, value) VALUES ('smtp_host', 'zzhost') ON CONFLICT (key) DO UPDATE SET value = 'zzhost'`)
		},
		"source-repo": func(t *testing.T) {
			exec(t, `UPDATE applications SET source_repo = 'http://zzhost/a.git' WHERE id = $1`, app)
		},
		"channel": func(t *testing.T) {
			enc, err := env.Config.Keyring.Encrypt([]byte(`{"server_url": "http://zzhost"}`))
			require.NoError(t, err)
			exec(t, `INSERT INTO notification_channels (name, type, config_encrypted) VALUES ('n', 'ntfy', $1)`, enc)
		},
	}
	reset := func(t *testing.T) {
		*env.Config = saved
		c.BackupRemoteConfigPath = ""
		exec(t, `DELETE FROM backup_destinations`)
		exec(t, `DELETE FROM git_provider_configs`)
		exec(t, `DELETE FROM git_integrations`)
		exec(t, `DELETE FROM registry_credentials`)
		exec(t, `DELETE FROM notification_channels`)
		exec(t, `DELETE FROM settings WHERE key = 'smtp_host'`)
		exec(t, `UPDATE applications SET source_repo = NULL`)
	}
	for name, set := range sources {
		t.Run(name, func(t *testing.T) {
			// Cleared first, so that a source left over cannot pass this case.
			reset(t)
			code, body := f.setAlias(t, "applications", app, "zzhost")
			require.Equal(t, http.StatusOK, code, "free before the source is set: %v", body)
			f.setAlias(t, "applications", app, nil)
			set(t)
			code, body = f.setAlias(t, "applications", app, "zzhost")
			assert.Equal(t, http.StatusBadRequest, code, "%v", body)
		})
	}
}

// An apply that may not use the alias still replaces what the containers carry.
func TestNetworkAlias_RefusedApplyLeavesTheAliasOff(t *testing.T) {
	f := newDepsFixture(t)
	resetAliasMock(t)
	app, db := f.app(t, "web"), f.database(t, "main")
	var slug string
	require.NoError(t, env.Pool.QueryRow(context.Background(), `SELECT slug FROM applications WHERE id = $1`, app).Scan(&slug))
	_, err := env.Pool.Exec(context.Background(), `INSERT INTO application_instances (application_id, process_type_id, idx, container_name, status)
		SELECT $1, id, 7, 'web-7', 'running' FROM application_process_types WHERE application_id = $1 AND routable`, app)
	require.NoError(t, err)
	saved := *env.Config
	env.Config.APIContainerName = "belune"
	env.Runtime.ConnectNetworkErr = errors.New("cannot attach")
	t.Cleanup(func() { *env.Config, env.Runtime.ConnectNetworkErr = saved, nil })

	code, body := f.setAlias(t, "applications", app, "api")
	assert.Equal(t, http.StatusBadGateway, code, "%v", body)
	assert.Contains(t, env.Runtime.SetAliasCalls, "web-7 belune-deps "+slug)
	for _, call := range env.Runtime.SetAliasCalls {
		assert.NotContains(t, call, ",api")
	}

	env.Runtime.SetAliasCalls = nil
	code, body = f.setAlias(t, "databases", db, "db")
	assert.Equal(t, http.StatusBadGateway, code, "%v", body)
	require.Len(t, env.Runtime.SetAliasCalls, 1)
	assert.True(t, strings.HasSuffix(env.Runtime.SetAliasCalls[0], " belune-deps "), env.Runtime.SetAliasCalls[0])
}
