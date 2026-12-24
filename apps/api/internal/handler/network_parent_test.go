package handler_test

import (
	"context"
	"fmt"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/belune-hq/belune/internal/testutil"
)

func (f depsFixture) setParent(t *testing.T, appID string, parent any) (int, map[string]any) {
	t.Helper()
	return f.do(t, "PUT", "network-parent", appID, map[string]any{"parent_application_id": parent})
}

func (f depsFixture) join(t *testing.T, child, parent string) {
	t.Helper()
	code, body := f.setParent(t, child, parent)
	require.Equal(t, http.StatusOK, code, "%v", body)
}

func (f depsFixture) addDomain(t *testing.T, appID, host string, port int) (int, map[string]any) {
	t.Helper()
	body := map[string]any{"hostname": host, "ssl_enabled": false, "force_https": false, "ssl_mode": "off"}
	if port != 0 {
		body["container_port"] = port
	}
	return f.do(t, "POST", "domains", appID, body)
}

func mustExec(t *testing.T, sql string, args ...any) {
	t.Helper()
	_, err := env.Pool.Exec(context.Background(), sql, args...)
	require.NoError(t, err)
}

func TestNetworkParent_SetClearAndResponses(t *testing.T) {
	f := newDepsFixture(t)
	vpn, torrent := f.app(t, "gluetun"), f.app(t, "qbittorrent")

	code, body := f.setParent(t, torrent, vpn)
	require.Equal(t, http.StatusOK, code, "%v", body)
	require.Equal(t, vpn, body["parent_application_id"])
	require.Contains(t, body["note"], "next deployed")

	get := func(id string) map[string]any {
		resp := env.DoRequest(t, "GET", fmt.Sprintf("/api/projects/%s/applications/%s", f.projectID, id), nil, testutil.AuthHeader(f.member))
		return readJSONClose(t, resp)
	}
	child := get(torrent)
	require.Equal(t, vpn, child["network_parent_id"])
	require.Equal(t, "gluetun", child["network_parent"].(map[string]any)["name"])
	require.NotEmpty(t, child["network_parent"].(map[string]any)["status"])
	require.Equal(t, []any{}, child["network_children"])
	require.NotNil(t, child["config_changed_at"])
	parent := get(vpn)
	require.Nil(t, parent["network_parent"])
	require.Equal(t, "qbittorrent", parent["network_children"].([]any)[0].(map[string]any)["name"])

	// The list answers the same without a query per row.
	resp := env.DoRequest(t, "GET", fmt.Sprintf("/api/projects/%s/applications", f.projectID), nil, testutil.AuthHeader(f.member))
	for _, item := range testutil.ReadJSONArray(t, resp) {
		row := item.(map[string]any)
		if row["name"] == "qbittorrent" {
			require.Equal(t, "gluetun", row["network_parent"].(map[string]any)["name"])
		} else {
			require.Len(t, row["network_children"], 1)
		}
	}

	// Saving the same parent again must not count the child against itself.
	f.join(t, torrent, vpn)

	code, body = f.setParent(t, torrent, nil)
	require.Equal(t, http.StatusOK, code, "%v", body)
	require.Nil(t, get(torrent)["network_parent"])

	for name, bad := range map[string]any{"missing": map[string]any{}, "not a uuid": map[string]any{"parent_application_id": "x"}, "number": map[string]any{"parent_application_id": 1}} {
		code, _ = f.do(t, "PUT", "network-parent", torrent, bad)
		require.Equal(t, http.StatusBadRequest, code, name)
	}
	code, _ = f.setParent(t, torrent, torrent)
	require.Equal(t, http.StatusBadRequest, code)

	other := extractID(env.CreateProject(t, f.member, "Other", "other")["id"])
	foreign := extractID(env.CreateApplication(t, f.member, other, map[string]any{"name": "far", "type": "image", "build_type": "image", "source_image": "busybox:latest"})["id"])
	code, body = f.setParent(t, torrent, foreign)
	require.Equal(t, http.StatusBadRequest, code)
	require.Contains(t, body["error"], "not found in this project")
}

func TestNetworkParent_EveryReasonAtOnce(t *testing.T) {
	f := newDepsFixture(t)
	parent, child := f.app(t, "gluetun"), f.app(t, "qbittorrent")
	grandparent, grandchild := f.app(t, "outer"), f.app(t, "inner")
	f.join(t, parent, grandparent)
	f.join(t, grandchild, child)

	mustExec(t, `UPDATE applications SET run_mode = 'job' WHERE id = $1`, child)
	mustExec(t, `UPDATE applications SET preview_branch_pattern = 'feat/*' WHERE id = $1`, parent)
	mustExec(t, `UPDATE application_process_types SET replicas = 2 WHERE application_id = $1`, parent)
	mustExec(t, `INSERT INTO application_process_types (application_id, name, replicas, routable) VALUES ($1, 'worker', 1, false)`, child)
	mustExec(t, `INSERT INTO application_ports (application_id, protocol, host_port, container_port) VALUES ($1, 'tcp', 6881, 6881)`, child)
	mustExec(t, `UPDATE applications SET runtime_settings = '{"extra_hosts":["db:10.0.0.5"]}' WHERE id = $1`, child)
	mustExec(t, `UPDATE applications SET container_port = 8080 WHERE id = $1`, child)
	mustExec(t, `INSERT INTO domains (application_id, hostname, ssl_enabled, force_https, ssl_mode, path, container_port) VALUES ($1, 'vpn.example.com', false, false, 'off', '/', 8080)`, parent)
	mustExec(t, `INSERT INTO application_dependencies (application_id, depends_on_application_id, condition) VALUES ($1, $2, 'ready')`, parent, child)

	code, body := f.setParent(t, child, parent)
	require.Equal(t, http.StatusBadRequest, code)
	msg := fmt.Sprint(body["error"])
	for _, want := range []string{
		"gluetun itself runs inside another application's network",
		"inner already run(s) inside qbittorrent's network",
		"qbittorrent is a job",
		"gluetun has previews enabled",
		`gluetun runs 2 replicas`,
		`qbittorrent has an extra process type "worker"`,
		"add them on gluetun instead",
		"extra hosts",
		"port 8080 is used by both the domain vpn.example.com on gluetun and by qbittorrent",
		"dependency cycle",
	} {
		assert.Contains(t, msg, want)
	}
	var set bool
	require.NoError(t, env.Pool.QueryRow(context.Background(), `SELECT network_parent_id IS NOT NULL FROM applications WHERE id = $1`, child).Scan(&set))
	require.False(t, set, "a refused save changes nothing")
}

func TestNetworkParent_SiblingsCannotShareAPort(t *testing.T) {
	f := newDepsFixture(t)
	vpn, a, b := f.app(t, "gluetun"), f.app(t, "sonarr"), f.app(t, "radarr")
	mustExec(t, `UPDATE applications SET container_port = 8989 WHERE id = ANY($1::uuid[])`, []string{a, b})
	f.join(t, a, vpn)
	code, body := f.setParent(t, b, vpn)
	require.Equal(t, http.StatusBadRequest, code)
	require.Contains(t, body["error"], "port 8989 is used by both sonarr and radarr")
}

func TestNetworkParent_CycleThroughTheParentEdgeIsRefused(t *testing.T) {
	f := newDepsFixture(t)
	vpn, torrent := f.app(t, "gluetun"), f.app(t, "qbittorrent")
	f.join(t, torrent, vpn)
	code, body := f.put(t, f.member, vpn, deps(appDep(torrent)))
	require.Equal(t, http.StatusBadRequest, code)
	require.Contains(t, body["error"], "gluetun → qbittorrent → gluetun")
}

// Every way the shared network could be broken after it was set up.
func TestNetworkParent_GuardsOnLaterChanges(t *testing.T) {
	f := newDepsFixture(t)
	vpn, torrent := f.app(t, "gluetun"), f.app(t, "qbittorrent")
	mustExec(t, `UPDATE applications SET container_port = 8080 WHERE id = $1`, torrent)
	mustExec(t, `UPDATE applications SET container_port = 8000 WHERE id = $1`, vpn)
	f.join(t, torrent, vpn)

	refused := func(t *testing.T, code int, body map[string]any, want string) {
		t.Helper()
		require.Equal(t, http.StatusBadRequest, code, "%v", body)
		require.Contains(t, fmt.Sprint(body["error"]), want)
	}
	for name, id := range map[string]string{"parent": vpn, "child": torrent} {
		t.Run(name, func(t *testing.T) {
			code, body := f.do(t, "POST", "process-types", id, map[string]any{"name": "worker", "command": "x", "replicas": 1})
			refused(t, code, body, "extra process types")

			var pt string
			require.NoError(t, env.Pool.QueryRow(context.Background(), `SELECT id::text FROM application_process_types WHERE application_id = $1`, id).Scan(&pt))
			code, body = f.do(t, "PUT", "process-types/"+pt, id, map[string]any{"replicas": 2})
			refused(t, code, body, "more or fewer than one replica")

			code, body = f.runMode(t, f.member, id, map[string]any{"run_mode": "job"})
			refused(t, code, body, "shares its network")

			code, body = f.do(t, "PUT", "previews/config", id, map[string]any{"preview_branch_pattern": "feat/*"})
			refused(t, code, body, "preview environments")
		})
	}

	code, body := f.do(t, "PUT", "runtime-settings", torrent, map[string]any{"extra_hosts": []string{"db:10.0.0.5"}})
	refused(t, code, body, "cannot have extra hosts")
	code, body = f.do(t, "PUT", "runtime-settings", vpn, map[string]any{"extra_hosts": []string{"db:10.0.0.5"}})
	require.Equal(t, http.StatusOK, code, "the parent keeps its own hosts file: %v", body)

	resp := env.DoRequest(t, "PUT", fmt.Sprintf("/api/projects/%s/applications/%s/ports", f.projectID, torrent),
		map[string]any{"ports": []map[string]any{{"protocol": "tcp", "host_port": 6881, "container_port": 6881, "access": "local"}}}, testutil.AuthHeader(f.admin))
	code = resp.StatusCode
	refused(t, code, readJSONClose(t, resp), "add the port on gluetun instead")

	// A domain on the parent at the child's port would reach the child.
	code, body = f.addDomain(t, vpn, "steal.example.com", 8080)
	refused(t, code, body, "port 8080 is used by both the domain steal.example.com on gluetun and by qbittorrent")
	var n int
	require.NoError(t, env.Pool.QueryRow(context.Background(), `SELECT count(*) FROM domains`).Scan(&n))
	require.Zero(t, n)

	// The child's own domain is how it is reached, and a parent domain elsewhere is fine.
	code, body = f.addDomain(t, torrent, "torrent.example.com", 0)
	require.Equal(t, http.StatusCreated, code, "%v", body)
	code, body = f.addDomain(t, vpn, "vpn.example.com", 0)
	require.Equal(t, http.StatusCreated, code, "%v", body)
	domainID := extractID(body["id"])

	code, body = f.do(t, "PUT", "domains/"+domainID, vpn, map[string]any{"hostname": "vpn.example.com", "ssl_mode": "off", "container_port": 8080})
	refused(t, code, body, "port 8080")

	// The reverse: moving a port onto one the parent's domain already uses.
	code, body = f.do(t, "PUT", "health-check", torrent, map[string]any{"type": "none", "container_port": 8000})
	refused(t, code, body, "port 8000")
	code, body = f.addDomain(t, torrent, "second.example.com", 8000)
	refused(t, code, body, "port 8000")

	// The parent cannot become a child, nor the child a parent.
	third := f.app(t, "third")
	code, body = f.setParent(t, vpn, third)
	refused(t, code, body, "cannot be both")
	code, body = f.setParent(t, third, torrent)
	refused(t, code, body, "itself runs inside another application's network")

	resp = env.DoRequest(t, "DELETE", fmt.Sprintf("/api/projects/%s/applications/%s", f.projectID, vpn), nil, testutil.AuthHeader(f.member))
	require.Equal(t, http.StatusConflict, resp.StatusCode)
	require.Contains(t, readJSONClose(t, resp)["error"], "qbittorrent")

	// A child that was cleared but not yet redeployed is still inside.
	mustExec(t, `UPDATE applications SET network_joined_id = $2 WHERE id = $1`, torrent, vpn)
	code, body = f.setParent(t, torrent, nil)
	require.Equal(t, http.StatusOK, code, "%v", body)
	resp = env.DoRequest(t, "DELETE", fmt.Sprintf("/api/projects/%s/applications/%s", f.projectID, vpn), nil, testutil.AuthHeader(f.member))
	require.Equal(t, http.StatusConflict, resp.StatusCode)
	_ = resp.Body.Close()
}

// Deleting a whole project removes parent and child together and must not trip on it.
func TestNetworkParent_ProjectDeleteIsNotBlocked(t *testing.T) {
	f := newDepsFixture(t)
	vpn, torrent := f.app(t, "gluetun"), f.app(t, "qbittorrent")
	f.join(t, torrent, vpn)
	resp := env.DoRequest(t, "DELETE", "/api/projects/"+f.projectID, nil, testutil.AuthHeader(f.member))
	require.Equal(t, http.StatusOK, resp.StatusCode)
	_ = resp.Body.Close()
}
