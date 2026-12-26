package handler_test

import (
	"context"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/belune-hq/belune/internal/service"
	"github.com/belune-hq/belune/internal/testutil"
)

func (f depsFixture) runMode(t *testing.T, token, appID string, body any) (int, map[string]any) {
	t.Helper()
	resp := env.DoRequest(t, "PUT", fmt.Sprintf("/api/projects/%s/applications/%s/run-mode", f.projectID, appID), body, testutil.AuthHeader(token))
	code := resp.StatusCode
	return code, readJSONClose(t, resp)
}

func (f depsFixture) do(t *testing.T, method, sub, appID string, body any) (int, map[string]any) {
	t.Helper()
	resp := env.DoRequest(t, method, fmt.Sprintf("/api/projects/%s/applications/%s/%s", f.projectID, appID, sub), body, testutil.AuthHeader(f.member))
	code := resp.StatusCode
	return code, readJSONClose(t, resp)
}

func (f depsFixture) makeJob(t *testing.T, appID string) {
	t.Helper()
	code, body := f.runMode(t, f.member, appID, map[string]any{"run_mode": "job", "job_timeout_seconds": nil})
	require.Equal(t, http.StatusOK, code, "%v", body)
}

func TestRunMode_SwitchToJobAndBack(t *testing.T) {
	f := newDepsFixture(t)
	a := f.app(t, "migrate")
	code, body := f.runMode(t, f.member, a, map[string]any{"run_mode": "job", "job_timeout_seconds": 120})
	require.Equal(t, http.StatusOK, code, "%v", body)
	require.Equal(t, "job", body["run_mode"])
	require.EqualValues(t, 120, body["job_timeout_seconds"])
	require.Contains(t, body["note"], "next deploy")

	resp := env.DoRequest(t, "GET", fmt.Sprintf("/api/projects/%s/applications/%s", f.projectID, a), nil, testutil.AuthHeader(f.member))
	got := readJSONClose(t, resp)
	require.Equal(t, "job", got["run_mode"])

	code, _ = f.runMode(t, f.member, a, map[string]any{"run_mode": "service", "job_timeout_seconds": nil})
	require.Equal(t, http.StatusOK, code)
}

func TestRunMode_Validation(t *testing.T) {
	f := newDepsFixture(t)
	a := f.app(t, "x")
	for name, body := range map[string]any{
		"bad mode":      map[string]any{"run_mode": "cron"},
		"timeout small": map[string]any{"run_mode": "job", "job_timeout_seconds": 5},
		"timeout large": map[string]any{"run_mode": "job", "job_timeout_seconds": 2401},
		"unknown field": map[string]any{"run_mode": "job", "extra": 1},
	} {
		t.Run(name, func(t *testing.T) {
			code, _ := f.runMode(t, f.member, a, body)
			require.Equal(t, http.StatusBadRequest, code)
		})
	}
}

func TestRunMode_ServiceToJobRefusedWithEveryReason(t *testing.T) {
	f := newDepsFixture(t)
	a := f.app(t, "busy")
	ctx := context.Background()
	_, err := env.Pool.Exec(ctx, `INSERT INTO domains (application_id, hostname, ssl_enabled, force_https, ssl_mode, path) VALUES ($1, 'busy.example.com', false, false, 'off', '/')`, a)
	require.NoError(t, err)
	_, err = env.Pool.Exec(ctx, `INSERT INTO application_ports (application_id, protocol, host_port, container_port) VALUES ($1, 'tcp', 25565, 25565)`, a)
	require.NoError(t, err)
	_, err = env.Pool.Exec(ctx, `UPDATE application_process_types SET replicas = 2 WHERE application_id = $1`, a)
	require.NoError(t, err)
	_, err = env.Pool.Exec(ctx, `INSERT INTO application_process_types (application_id, name, replicas, routable) VALUES ($1, 'worker', 1, false)`, a)
	require.NoError(t, err)
	_, err = env.Pool.Exec(ctx, `INSERT INTO application_scheduled_tasks (application_id, name, command, cron, timezone, enabled, timeout_seconds, keep_runs) VALUES ($1, 't', 'true', '* * * * *', 'UTC', true, 60, 5)`, a)
	require.NoError(t, err)
	_, err = env.Pool.Exec(ctx, `UPDATE applications SET preview_branch_pattern = 'feat/*' WHERE id = $1`, a)
	require.NoError(t, err)

	code, body := f.runMode(t, f.member, a, map[string]any{"run_mode": "job"})
	require.Equal(t, http.StatusBadRequest, code)
	msg := fmt.Sprint(body["error"])
	for _, want := range []string{"domain", "TCP/UDP port", "replicas", `"worker"`, "scheduled task", "previews"} {
		require.Contains(t, msg, want, "every reason must be listed at once")
	}
	var mode string
	require.NoError(t, env.Pool.QueryRow(ctx, `SELECT run_mode FROM applications WHERE id = $1`, a).Scan(&mode))
	require.Equal(t, "service", mode, "a refused switch changes nothing")
}

// Dependents wait for the right thing from the moment their target changes mode.
func TestRunMode_RederivesDependentConditions(t *testing.T) {
	f := newDepsFixture(t)
	web, target := f.app(t, "web"), f.app(t, "migrate")
	code, _ := f.put(t, f.member, web, deps(appDep(target)))
	require.Equal(t, http.StatusOK, code)
	cond := func() string {
		var c string
		require.NoError(t, env.Pool.QueryRow(context.Background(), `SELECT condition FROM application_dependencies`).Scan(&c))
		return c
	}
	require.Equal(t, "ready", cond())
	f.makeJob(t, target)
	require.Equal(t, "completed", cond())
	code, _ = f.runMode(t, f.member, target, map[string]any{"run_mode": "service"})
	require.Equal(t, http.StatusOK, code)
	require.Equal(t, "ready", cond())
}

func TestRunMode_WhileAJobTheseAreRefused(t *testing.T) {
	f := newDepsFixture(t)
	a := f.app(t, "job")
	f.makeJob(t, a)

	code, body := f.do(t, "POST", "domains", a, map[string]any{"hostname": "job.example.com", "ssl_mode": "off"})
	require.Equal(t, http.StatusBadRequest, code, "%v", body)
	require.Contains(t, body["error"], "job")

	resp := env.DoRequest(t, "PUT", fmt.Sprintf("/api/projects/%s/applications/%s/ports", f.projectID, a),
		map[string]any{"ports": []any{localPort("tcp", 25565, 25565)}}, testutil.AuthHeader(f.admin))
	require.Equal(t, http.StatusBadRequest, resp.StatusCode)
	require.Contains(t, readJSONClose(t, resp)["error"], "job")

	code, body = f.do(t, "POST", "process-types", a, map[string]any{"name": "worker", "command": "run"})
	require.Equal(t, http.StatusBadRequest, code, "%v", body)

	var ptID string
	require.NoError(t, env.Pool.QueryRow(context.Background(), `SELECT id::text FROM application_process_types WHERE application_id = $1`, a).Scan(&ptID))
	code, body = f.do(t, "PUT", "process-types/"+ptID, a, map[string]any{"replicas": 2})
	require.Equal(t, http.StatusBadRequest, code, "%v", body)

	code, body = f.do(t, "POST", "scheduled-tasks", a, map[string]any{"name": "t", "command": "true", "cron": "* * * * *"})
	require.Equal(t, http.StatusBadRequest, code, "%v", body)

	code, body = f.do(t, "PUT", "previews/config", a, map[string]any{"preview_branch_pattern": "feat/*", "preview_domain_template": "{branch}.example.com"})
	require.Equal(t, http.StatusBadRequest, code, "%v", body)
	// Clearing stays allowed.
	code, _ = f.do(t, "PUT", "previews/config", a, map[string]any{"preview_branch_pattern": "", "preview_domain_template": ""})
	require.Equal(t, http.StatusOK, code)

	code, body = f.do(t, "POST", "start", a, nil)
	require.Equal(t, http.StatusConflict, code, "%v", body)
	code, _ = f.do(t, "POST", "restart", a, nil)
	require.Equal(t, http.StatusConflict, code)
}

func TestRunMode_UpdateIsAudited(t *testing.T) {
	resetDB(t)
	auditSvc := service.NewAuditService(env.Queries)
	auditCtx, cancelAudit := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { auditSvc.Run(auditCtx); close(done) }()
	t.Cleanup(func() { cancelAudit(); <-done })
	env := testutil.SetupTestServer(env.Pool, env.Queries, auditSvc)
	t.Cleanup(func() { env.Server.Close(); _ = env.Redis.Close(); env.RedisSrv.Close() })
	admin := env.SetupAdmin(t, "rm-audit@test.com", "password123")
	pid := extractID(env.CreateProject(t, admin, "RM", "rm")["id"])
	a := extractID(env.CreateApplication(t, admin, pid, map[string]any{"name": "j", "type": "image", "build_type": "image", "source_image": "busybox:latest"})["id"])
	resp := env.DoRequest(t, "PUT", fmt.Sprintf("/api/projects/%s/applications/%s/run-mode", pid, a), map[string]any{"run_mode": "job"}, testutil.AuthHeader(admin))
	require.Equal(t, http.StatusOK, resp.StatusCode)
	_ = resp.Body.Close()
	require.Eventually(t, func() bool {
		var n int
		err := env.Pool.QueryRow(context.Background(), `SELECT count(*) FROM audit_logs WHERE action='application.run_mode.update' AND details->>'run_mode'='job'`).Scan(&n)
		return err == nil && n == 1
	}, 2*time.Second, 20*time.Millisecond)
}

// MCP has its own writer for domains; a job must be refused there too.
func TestRunMode_MCPCreateDomainIsRefusedForAJob(t *testing.T) {
	resetDB(t)
	adminToken := env.SetupAdmin(t, "mcp-job@test.com", "password123")
	projectID := extractID(env.CreateProject(t, adminToken, "P", "p")["id"])
	appID := extractID(minimalApp(t, adminToken, projectID)["id"])
	_, err := env.Pool.Exec(context.Background(), `UPDATE applications SET run_mode = 'job' WHERE id = $1`, appID)
	require.NoError(t, err)
	token := mintScoped(t, adminToken, []string{"write"})
	require.Contains(t, toolErrorText(t, callToolArgs(t, token, "create_domain", map[string]any{
		"application_id": appID, "hostname": "job.example.com",
	})), "job")
	var n int
	require.NoError(t, env.Pool.QueryRow(context.Background(), `SELECT count(*) FROM domains`).Scan(&n))
	require.Zero(t, n)
}

// The Compose import plan quotes this refusal, so its wording is pinned whole.
func TestRunMode_JobRefusalBody(t *testing.T) {
	f := newDepsFixture(t)
	a := f.app(t, "served")
	_, err := env.Pool.Exec(context.Background(), `INSERT INTO domains (application_id, hostname, ssl_enabled, force_https, ssl_mode, path) VALUES ($1, 'served.example.com', false, false, 'off', '/')`, a)
	require.NoError(t, err)

	code, body := f.runMode(t, f.member, a, map[string]any{"run_mode": "job"})
	require.Equal(t, http.StatusBadRequest, code)
	require.Equal(t, map[string]any{"error": "cannot become a job: it has 1 domain(s); remove them first"}, body)
}
