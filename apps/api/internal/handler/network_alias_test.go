package handler_test

import (
	"context"
	"net/http"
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
	env.Runtime.SetAliasCalls, env.Runtime.PeerNames = nil, nil
	t.Cleanup(func() { env.Runtime.SetAliasCalls, env.Runtime.PeerNames, env.Runtime.DaemonAPIVersion_ = nil, nil, "" })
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

	// A bare host Belune dials is reserved, unless its own network answers it.
	_, err := env.Pool.Exec(context.Background(), `UPDATE applications SET source_repo = 'http://gitea:3000/a/b.git' WHERE id = $1`, app)
	require.NoError(t, err)
	code, body := f.setAlias(t, "applications", app, "gitea")
	assert.Equal(t, http.StatusBadRequest, code, "%v", body)
	assert.Contains(t, body["error"], "Belune itself connects to")
	env.Config.APIContainerName = "belune"
	t.Cleanup(func() { env.Config.APIContainerName = "" })
	env.Runtime.PeerNames = []string{"gitea"}
	code, body = f.setAlias(t, "applications", app, "gitea")
	assert.Equal(t, http.StatusOK, code, "%v", body)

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
