package handler_test

import (
	"context"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/belune-hq/belune/internal/proxy/capability"
	"github.com/belune-hq/belune/internal/runtime"
	"github.com/belune-hq/belune/internal/service"
	"github.com/belune-hq/belune/internal/testutil"
	"github.com/belune-hq/belune/internal/worker"
)

var l4Caddy = capability.NewSet("http.handlers.reverse_proxy", capability.ModuleLayer4)

type portsFixture struct {
	admin, member, projectID, appID string
}

func newPortsFixture(t *testing.T) portsFixture {
	t.Helper()
	resetDB(t)
	env.Asynq.Tasks = nil
	t.Cleanup(func() {
		env.Capabilities.Set(capability.Set{})
		env.Runtime.InspectStates = nil
		env.Asynq.Tasks = nil
	})
	admin := env.SetupAdmin(t, "ports-admin@test.com", "password123")
	_, member := createMember(t, admin, "ports-member@test.com")
	pid := extractID(env.CreateProject(t, member, "Ports", "ports")["id"])
	app := env.CreateApplication(t, member, pid, map[string]any{"name": "Game", "type": "image", "build_type": "image", "source_image": "busybox:latest"})
	return portsFixture{admin: admin, member: member, projectID: pid, appID: extractID(app["id"])}
}

func (f portsFixture) pathFor(appID string) string {
	return fmt.Sprintf("/api/projects/%s/applications/%s/ports", f.projectID, appID)
}

func (f portsFixture) put(t *testing.T, token string, ports ...map[string]any) (int, map[string]any) {
	t.Helper()
	if ports == nil {
		ports = []map[string]any{} // an empty list, which is not the same as a missing one
	}
	return f.putTo(t, f.appID, token, map[string]any{"ports": ports})
}

func (f portsFixture) putTo(t *testing.T, appID, token string, body any) (int, map[string]any) {
	t.Helper()
	resp := env.DoRequest(t, "PUT", f.pathFor(appID), body, testutil.AuthHeader(token))
	code := resp.StatusCode
	return code, readJSONClose(t, resp)
}

func localPort(proto string, host, ctr int) map[string]any {
	return map[string]any{"protocol": proto, "host_port": host, "container_port": ctr, "access": "local", "allow_cidrs": []string{}}
}

func publicPort(proto string, host, ctr int, cidrs ...string) map[string]any {
	return map[string]any{"protocol": proto, "host_port": host, "container_port": ctr, "access": "public", "allow_cidrs": cidrs}
}

func reconcileTasks() int {
	n := 0
	for _, task := range env.Asynq.Tasks {
		if task.TypeName == worker.TypeReconcileAppPorts {
			n++
		}
	}
	return n
}

func TestAppPorts_MemberCanReadButNotWrite(t *testing.T) {
	f := newPortsFixture(t)
	code, _ := f.put(t, f.member, localPort("tcp", 25565, 25565))
	require.Equal(t, http.StatusForbidden, code)

	code, _ = f.put(t, f.admin, localPort("tcp", 25565, 25565))
	require.Equal(t, http.StatusOK, code)

	resp := env.DoRequest(t, "GET", f.pathFor(f.appID), nil, testutil.AuthHeader(f.member))
	require.Equal(t, http.StatusOK, resp.StatusCode)
	body := testutil.ReadJSON(t, resp)
	require.Len(t, body["ports"], 1, "the member sees the port the admin added")
	require.Equal(t, "none", body["proxy"].(map[string]any)["state"], "no proxy container exists in this test")
}

func TestAppPorts_AdminPATIsRefused(t *testing.T) {
	f := newPortsFixture(t)
	resp := env.DoRequest(t, "POST", "/api/tokens", map[string]any{"name": "pat", "scopes": service.AllScopes}, testutil.AuthHeader(f.admin))
	require.Equal(t, http.StatusCreated, resp.StatusCode)
	pat := testutil.ReadJSON(t, resp)["token"].(string)

	code, body := f.put(t, pat, localPort("tcp", 25565, 25565))
	require.Contains(t, []int{http.StatusForbidden, http.StatusUnauthorized}, code, "%v", body)
	var n int
	require.NoError(t, env.Pool.QueryRow(context.Background(), `SELECT count(*) FROM application_ports`).Scan(&n))
	require.Zero(t, n, "a leaked admin PAT must not be able to publish host ports")
	require.Zero(t, reconcileTasks())
}

func TestAppPorts_ValidationIs400(t *testing.T) {
	f := newPortsFixture(t)
	cases := map[string]map[string]any{
		"ssh":                  localPort("tcp", 22, 22),
		"http":                 localPort("tcp", 80, 80),
		"https":                localPort("udp", 443, 443),
		"public without list":  publicPort("tcp", 25565, 25565),
		"bad protocol":         localPort("icmp", 1000, 1000),
		"local with allowlist": {"protocol": "tcp", "host_port": 1000, "container_port": 1000, "access": "local", "allow_cidrs": []string{"10.0.0.0/8"}},
		"bad cidr":             publicPort("tcp", 25565, 25565, "everyone"),
		"port out of range":    localPort("tcp", 70000, 1),
		"unknown access":       {"protocol": "tcp", "host_port": 1000, "container_port": 1000, "access": "world"},
	}
	for name, p := range cases {
		code, body := f.put(t, f.admin, p)
		require.Equal(t, http.StatusBadRequest, code, "%s -> %v", name, body)
	}
	code, _ := f.put(t, f.admin, localPort("tcp", 1000, 1), localPort("tcp", 1000, 2))
	require.Equal(t, http.StatusBadRequest, code, "duplicate (protocol, host port)")

	code, _ = f.putTo(t, f.appID, f.admin, map[string]any{"ports": []any{}, "extra": true})
	require.Equal(t, http.StatusBadRequest, code, "unknown fields are refused")
	code, _ = f.putTo(t, f.appID, f.admin, map[string]any{})
	require.Equal(t, http.StatusBadRequest, code, "a missing list is not an empty one")
	require.Zero(t, reconcileTasks())
}

func TestAppPorts_ReplaceCanonicalisesAndEnqueuesReconcile(t *testing.T) {
	f := newPortsFixture(t)
	code, body := f.put(t, f.admin, publicPort("udp", 51820, 51820, "192.168.1.77/24", "10.0.0.1"), localPort("tcp", 25565, 25565))
	require.Equal(t, http.StatusOK, code, "%v", body)
	ports := body["ports"].([]any)
	require.Len(t, ports, 2)
	// Ordered by protocol, then port; allowlist canonicalised.
	require.Equal(t, "tcp", ports[0].(map[string]any)["protocol"])
	udp := ports[1].(map[string]any)
	require.Equal(t, []any{"192.168.1.0/24", "10.0.0.1/32"}, udp["allow_cidrs"])
	require.Equal(t, 1, reconcileTasks())

	// Full replace: the earlier rows are gone.
	code, body = f.put(t, f.admin, localPort("tcp", 1883, 1883))
	require.Equal(t, http.StatusOK, code)
	require.Len(t, body["ports"], 1)
	require.Equal(t, 2, reconcileTasks())

	// An empty list clears everything and still reconciles (to remove the proxy).
	code, body = f.put(t, f.admin)
	require.Equal(t, http.StatusOK, code)
	require.Empty(t, body["ports"])
	require.Equal(t, 3, reconcileTasks())
}

func TestAppPorts_ConflictWithAnotherApplicationIs409(t *testing.T) {
	f := newPortsFixture(t)
	code, _ := f.put(t, f.admin, localPort("tcp", 25565, 25565))
	require.Equal(t, http.StatusOK, code)

	other := env.CreateApplication(t, f.admin, f.projectID, map[string]any{"name": "Other", "type": "image", "build_type": "image", "source_image": "busybox:latest"})
	otherID := extractID(other["id"])

	code, body := f.putTo(t, otherID, f.admin, map[string]any{"ports": []any{localPort("tcp", 25565, 1)}})
	require.Equal(t, http.StatusConflict, code, "%v", body)
	require.Contains(t, body["error"], "tcp/25565")
	require.Contains(t, body["error"], "another application")
	require.NotContains(t, body["error"], "Game", "the other application is not named")

	// TCP and UDP on one number are different ports.
	code, _ = f.putTo(t, otherID, f.admin, map[string]any{"ports": []any{localPort("udp", 25565, 1)}})
	require.Equal(t, http.StatusOK, code)

	// A failed replace leaves the application's own rows alone (one transaction).
	code, _ = f.putTo(t, otherID, f.admin, map[string]any{"ports": []any{localPort("udp", 30000, 1), localPort("tcp", 25565, 1)}})
	require.Equal(t, http.StatusConflict, code)
	resp := env.DoRequest(t, "GET", f.pathFor(otherID), nil, testutil.AuthHeader(f.admin))
	got := testutil.ReadJSON(t, resp)["ports"].([]any)
	require.Len(t, got, 1)
	require.EqualValues(t, 25565, got[0].(map[string]any)["host_port"])
}

func TestAppPorts_SameApplicationCanResaveItsOwnPorts(t *testing.T) {
	f := newPortsFixture(t)
	for range 2 {
		code, body := f.put(t, f.admin, localPort("tcp", 25565, 25565))
		require.Equal(t, http.StatusOK, code, "%v", body)
	}
}

func TestAppPorts_PreviewApplicationIsRefused(t *testing.T) {
	f := newPortsFixture(t)
	app2 := env.CreateApplication(t, f.member, f.projectID, map[string]any{"name": "Preview", "type": "image", "build_type": "image", "source_image": "busybox:latest"})
	previewID := extractID(app2["id"])
	_, err := env.Pool.Exec(context.Background(), `UPDATE applications SET parent_application_id = $1, branch = 'feat/x' WHERE id = $2`, f.appID, previewID)
	require.NoError(t, err)

	code, body := f.putTo(t, previewID, f.admin, map[string]any{"ports": []any{localPort("tcp", 25565, 25565)}})
	require.Equal(t, http.StatusBadRequest, code)
	require.Contains(t, body["error"], "preview")
	var n int
	require.NoError(t, env.Pool.QueryRow(context.Background(), `SELECT count(*) FROM application_ports`).Scan(&n))
	require.Zero(t, n)
}

func TestAppPorts_RefusedOnlyWhenCaddyIsKnownToLackLayer4(t *testing.T) {
	f := newPortsFixture(t)

	// Unknown (the probe could not ask): stored, the worker decides.
	code, _ := f.put(t, f.admin, localPort("tcp", 25565, 25565))
	require.Equal(t, http.StatusOK, code, "unknown must not claim the module is missing")

	// A Caddy that answered and has no layer4: new ports are refused...
	env.Capabilities.Set(capability.NewSet("http.handlers.reverse_proxy"))
	code, body := f.put(t, f.admin, localPort("tcp", 1883, 1883))
	require.Equal(t, http.StatusConflict, code)
	require.Contains(t, body["error"], "layer4")

	resp := env.DoRequest(t, "GET", f.pathFor(f.appID), nil, testutil.AuthHeader(f.admin))
	view := testutil.ReadJSON(t, resp)
	require.Equal(t, false, view["available"])
	require.Equal(t, "unavailable", view["capability"])

	// ...but clearing always works.
	code, _ = f.put(t, f.admin)
	require.Equal(t, http.StatusOK, code, "an install that swapped its Caddy must still be able to remove ports")

	env.Capabilities.Set(l4Caddy)
	resp = env.DoRequest(t, "GET", f.pathFor(f.appID), nil, testutil.AuthHeader(f.admin))
	view = testutil.ReadJSON(t, resp)
	require.Equal(t, true, view["available"])
	require.Equal(t, "available", view["capability"])
}

func TestAppPorts_ProxyStateComesFromDocker(t *testing.T) {
	f := newPortsFixture(t)
	code, _ := f.put(t, f.admin, localPort("tcp", 8080, 8080))
	require.Equal(t, http.StatusOK, code)

	slug := env.Pool
	_ = slug
	var appSlug string
	require.NoError(t, env.Pool.QueryRow(context.Background(), `SELECT slug FROM applications WHERE id = $1`, f.appID).Scan(&appSlug))

	state := func() map[string]any {
		resp := env.DoRequest(t, "GET", f.pathFor(f.appID), nil, testutil.AuthHeader(f.admin))
		return testutil.ReadJSON(t, resp)["proxy"].(map[string]any)
	}
	env.Runtime.InspectStates = map[string]*runtime.ContainerState{
		appSlug + "-ports": {Status: "created", Error: "Bind for 127.0.0.1:8080 failed: port is already allocated"},
	}
	got := state()
	assert.Equal(t, "failed", got["state"])
	assert.Contains(t, got["error"], "port is already allocated", "Docker's own error is what the operator needs")

	env.Runtime.InspectStates[appSlug+"-ports"] = &runtime.ContainerState{Status: "running"}
	assert.Equal(t, "running", state()["state"])
}

func TestAppPorts_UpdateIsAudited(t *testing.T) {
	resetDB(t)
	auditSvc := service.NewAuditService(env.Queries)
	auditCtx, cancelAudit := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { auditSvc.Run(auditCtx); close(done) }()
	t.Cleanup(func() { cancelAudit(); <-done })
	env := testutil.SetupTestServer(env.Pool, env.Queries, auditSvc)
	t.Cleanup(func() { env.Server.Close(); _ = env.Redis.Close(); env.RedisSrv.Close() })
	admin := env.SetupAdmin(t, "ports-audit@test.com", "password123")
	pid := extractID(env.CreateProject(t, admin, "Ports", "ports")["id"])
	app := env.CreateApplication(t, admin, pid, map[string]any{"name": "Game", "type": "image", "build_type": "image", "source_image": "busybox:latest"})
	path := fmt.Sprintf("/api/projects/%s/applications/%s/ports", pid, extractID(app["id"]))

	resp := env.DoRequest(t, "PUT", path, map[string]any{"ports": []any{publicPort("tcp", 25565, 25565, "10.0.0.0/8")}}, testutil.AuthHeader(admin))
	require.Equal(t, http.StatusOK, resp.StatusCode)
	_ = resp.Body.Close()

	require.Eventually(t, func() bool {
		var n int
		err := env.Pool.QueryRow(context.Background(),
			`SELECT count(*) FROM audit_logs WHERE action='application.ports.update' AND details->'ports'->0->>'host_port'='25565' AND details->'ports'->0->'allow_cidrs'->>0='10.0.0.0/8'`).Scan(&n)
		return err == nil && n == 1
	}, 2*time.Second, 20*time.Millisecond)
	require.Equal(t, 1, func() int {
		n := 0
		for _, task := range env.Asynq.Tasks {
			if task.TypeName == worker.TypeReconcileAppPorts {
				n++
			}
		}
		return n
	}())
}

// Deleting an application takes its port proxy with it, in the same detached removal as
// its containers; left behind, it would hold the host ports until the orphan sweep.
func TestAppPorts_DeletingTheApplicationRemovesItsPortProxy(t *testing.T) {
	f := newPortsFixture(t)
	code, _ := f.put(t, f.admin, localPort("tcp", 25565, 25565))
	require.Equal(t, http.StatusOK, code)
	var slug string
	require.NoError(t, env.Pool.QueryRow(context.Background(), `SELECT slug FROM applications WHERE id = $1`, f.appID).Scan(&slug))
	env.Runtime.RemoveCalls = nil

	resp := env.DoRequest(t, "DELETE", fmt.Sprintf("/api/projects/%s/applications/%s", f.projectID, f.appID), nil, testutil.AuthHeader(f.member))
	require.Equal(t, http.StatusOK, resp.StatusCode)
	_ = resp.Body.Close()

	require.Contains(t, env.Runtime.RemoveCalls, slug+"-ports")
	var n int
	require.NoError(t, env.Pool.QueryRow(context.Background(), `SELECT count(*) FROM application_ports`).Scan(&n))
	require.Zero(t, n, "the rows cascade with the application")
}
