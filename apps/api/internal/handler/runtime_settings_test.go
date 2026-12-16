package handler_test

import (
	"context"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/belune-hq/belune/internal/service"
	"github.com/belune-hq/belune/internal/testutil"
)

func rsURL(pid, id, suffix string) string {
	return fmt.Sprintf("/api/projects/%s/applications/%s/%s", pid, id, suffix)
}

func TestRuntimeSettings_MemberRoundTripAuditAndValidation(t *testing.T) {
	resetDB(t)
	auditSvc := service.NewAuditService(env.Queries)
	auditCtx, cancelAudit := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { auditSvc.Run(auditCtx); close(done) }()
	t.Cleanup(func() { cancelAudit(); <-done })
	env := testutil.SetupTestServer(env.Pool, env.Queries, auditSvc)
	t.Cleanup(func() { env.Server.Close(); _ = env.Redis.Close(); env.RedisSrv.Close() })

	admin := env.SetupAdmin(t, "admin@test.com", "password123")
	_, member := createMember(t, admin, "rs-member@test.com")
	pid := extractID(env.CreateProject(t, member, "RS", "rs")["id"])
	app := env.CreateApplication(t, member, pid, map[string]any{"name": "Chrome", "type": "image", "build_type": "image", "source_image": "busybox:latest"})
	id := extractID(app["id"])
	url := rsURL(pid, id, "runtime-settings")
	hdr := testutil.AuthHeader(member)

	// A member may write it, and GET returns what PUT stored.
	body := map[string]any{"shm_size_bytes": 1 << 30, "user": "1000:1000", "stop_grace_seconds": 90}
	res := env.DoRequest(t, "PUT", url, body, hdr)
	require.Equal(t, http.StatusOK, res.StatusCode)
	_ = res.Body.Close()
	res = env.DoRequest(t, "GET", url, nil, hdr)
	require.Equal(t, http.StatusOK, res.StatusCode)
	got := testutil.ReadJSON(t, res)
	assert.EqualValues(t, 1<<30, got["shm_size_bytes"])
	assert.Equal(t, "1000:1000", got["user"])
	assert.EqualValues(t, 90, got["stop_grace_seconds"])

	// ...and the application response carries it.
	res = env.DoRequest(t, "GET", fmt.Sprintf("/api/projects/%s/applications/%s", pid, id), nil, hdr)
	require.Equal(t, http.StatusOK, res.StatusCode)
	appBody := testutil.ReadJSON(t, res)
	rs, _ := appBody["runtime_settings"].(map[string]any)
	assert.EqualValues(t, 90, rs["stop_grace_seconds"])

	require.Eventually(t, func() bool {
		var n int
		err := env.Pool.QueryRow(context.Background(), `SELECT count(*) FROM audit_logs WHERE action='update_application_runtime_settings'`).Scan(&n)
		return err == nil && n == 1
	}, 2*time.Second, 10*time.Millisecond)

	// An unknown key is a 400, not a silent no-op.
	res = env.DoRequest(t, "PUT", url, map[string]any{"shm_size": 1 << 30}, hdr)
	assert.Equal(t, http.StatusBadRequest, res.StatusCode)
	_ = res.Body.Close()
	// An invalid value is a 400.
	res = env.DoRequest(t, "PUT", url, map[string]any{"stop_signal": "SIGKILL"}, hdr)
	assert.Equal(t, http.StatusBadRequest, res.StatusCode)
	_ = res.Body.Close()
	// Neither failure disturbed what was stored.
	res = env.DoRequest(t, "GET", url, nil, hdr)
	assert.EqualValues(t, 90, testutil.ReadJSON(t, res)["stop_grace_seconds"])
}

// The memory limit and shm_size_bytes constrain each other, in both directions.
func TestRuntimeSettings_ShmAndMemoryLimitConstrainEachOther(t *testing.T) {
	resetDB(t)
	admin := env.SetupAdmin(t, "admin@test.com", "password123")
	pid := extractID(env.CreateProject(t, admin, "RS", "rs")["id"])
	app := env.CreateApplication(t, admin, pid, map[string]any{"name": "A", "type": "image", "build_type": "image", "source_image": "busybox:latest"})
	id := extractID(app["id"])
	hdr := testutil.AuthHeader(admin)
	put := func(suffix string, body any) int {
		res := env.DoRequest(t, "PUT", rsURL(pid, id, suffix), body, hdr)
		defer func() { _ = res.Body.Close() }()
		return res.StatusCode
	}

	require.Equal(t, http.StatusOK, put("resources", map[string]any{"cpu_limit": 0, "memory_limit": 512 << 20}))
	// shm above the limit: refused. At the limit: fine.
	assert.Equal(t, http.StatusBadRequest, put("runtime-settings", map[string]any{"shm_size_bytes": 1 << 30}))
	require.Equal(t, http.StatusOK, put("runtime-settings", map[string]any{"shm_size_bytes": 256 << 20}))
	// Lowering the limit below the stored shm: refused. Above it: fine.
	assert.Equal(t, http.StatusBadRequest, put("resources", map[string]any{"cpu_limit": 0, "memory_limit": 128 << 20}))
	assert.Equal(t, http.StatusOK, put("resources", map[string]any{"cpu_limit": 0, "memory_limit": 256 << 20}))
	// Removing the limit is always allowed.
	assert.Equal(t, http.StatusOK, put("resources", map[string]any{"cpu_limit": 0, "memory_limit": 0}))
}

// The reason the settings have their own endpoint: PUT …/runtime replaces both of
// its fields on every call, so a client still sending the old two-field body must
// leave the new document alone.
func TestRuntimeSettings_OldRuntimeBodyLeavesThemUntouched(t *testing.T) {
	resetDB(t)
	admin := env.SetupAdmin(t, "admin@test.com", "password123")
	pid := extractID(env.CreateProject(t, admin, "RS", "rs")["id"])
	app := env.CreateApplication(t, admin, pid, map[string]any{"name": "A", "type": "image", "build_type": "image", "source_image": "busybox:latest"})
	id := extractID(app["id"])
	hdr := testutil.AuthHeader(admin)

	res := env.DoRequest(t, "PUT", rsURL(pid, id, "runtime-settings"), map[string]any{"user": "www-data", "init": true}, hdr)
	require.Equal(t, http.StatusOK, res.StatusCode)
	_ = res.Body.Close()

	res = env.DoRequest(t, "PUT", rsURL(pid, id, "runtime"), map[string]any{"readonly_rootfs": true, "container_caps": "minimal"}, hdr)
	require.Equal(t, http.StatusOK, res.StatusCode)
	_ = res.Body.Close()

	res = env.DoRequest(t, "GET", rsURL(pid, id, "runtime-settings"), nil, hdr)
	got := testutil.ReadJSON(t, res)
	assert.Equal(t, "www-data", got["user"])
	assert.Equal(t, true, got["init"])
}
