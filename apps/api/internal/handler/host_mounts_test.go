package handler_test

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/belune-hq/belune/internal/service"
	"github.com/belune-hq/belune/internal/testutil"
)

type hmFixture struct {
	admin, member, projectID, appID string
}

func newHMFixture(t *testing.T) hmFixture {
	t.Helper()
	resetDB(t)
	admin := env.SetupAdmin(t, "hm-admin@test.com", "password123")
	_, member := createMember(t, admin, "hm-member@test.com")
	pid := extractID(env.CreateProject(t, member, "HM", "hm")["id"])
	app := env.CreateApplication(t, member, pid, map[string]any{"name": "Media", "type": "image", "build_type": "image", "source_image": "busybox:latest"})
	return hmFixture{admin: admin, member: member, projectID: pid, appID: extractID(app["id"])}
}

func (f hmFixture) path(suffix string) string {
	return fmt.Sprintf("/api/projects/%s/applications/%s/host-mounts%s", f.projectID, f.appID, suffix)
}

func (f hmFixture) post(t *testing.T, token string, body any) (int, map[string]any) {
	t.Helper()
	resp := env.DoRequest(t, "POST", f.path(""), body, testutil.AuthHeader(token))
	code := resp.StatusCode
	return code, readJSONClose(t, resp)
}

func hm(host, mount string) map[string]any {
	return map[string]any{"host_path": host, "mount_path": mount}
}

func TestHostMounts_MemberCannotMutateButCanList(t *testing.T) {
	f := newHMFixture(t)
	code, _ := f.post(t, f.member, hm("/mnt/media", "/media"))
	require.Equal(t, http.StatusForbidden, code)

	code, created := f.post(t, f.admin, hm("/mnt/media", "/media"))
	require.Equal(t, http.StatusCreated, code)
	id := extractID(created["id"])

	resp := env.DoRequest(t, "DELETE", f.path("/"+id), nil, testutil.AuthHeader(f.member))
	require.Equal(t, http.StatusForbidden, resp.StatusCode)
	_ = resp.Body.Close()

	resp = env.DoRequest(t, "GET", f.path(""), nil, testutil.AuthHeader(f.member))
	require.Equal(t, http.StatusOK, resp.StatusCode)
	list := testutil.ReadJSONArray(t, resp)
	require.Len(t, list, 1, "the member sees the mount the admin added")
}

func TestHostMounts_AdminPATIsRefused(t *testing.T) {
	f := newHMFixture(t)
	resp := env.DoRequest(t, "POST", "/api/tokens", map[string]any{"name": "pat", "scopes": service.AllScopes}, testutil.AuthHeader(f.admin))
	require.Equal(t, http.StatusCreated, resp.StatusCode)
	pat := testutil.ReadJSON(t, resp)["token"].(string)

	code, body := f.post(t, pat, hm("/mnt/media", "/media"))
	require.Contains(t, []int{http.StatusForbidden, http.StatusUnauthorized}, code, "%v", body)
	var n int
	require.NoError(t, env.Pool.QueryRow(context.Background(), `SELECT count(*) FROM application_host_mounts`).Scan(&n))
	require.Zero(t, n, "a leaked admin PAT must not be able to mount the host")
}

func TestHostMounts_AdminCreateDefaultsReadOnlyAndAudits(t *testing.T) {
	resetDB(t)
	// The audit writer is a background goroutine the shared env does not run.
	auditSvc := service.NewAuditService(env.Queries)
	auditCtx, cancelAudit := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { auditSvc.Run(auditCtx); close(done) }()
	t.Cleanup(func() { cancelAudit(); <-done })
	env := testutil.SetupTestServer(env.Pool, env.Queries, auditSvc)
	t.Cleanup(func() { env.Server.Close(); _ = env.Redis.Close(); env.RedisSrv.Close() })
	admin := env.SetupAdmin(t, "hm-audit@test.com", "password123")
	pid := extractID(env.CreateProject(t, admin, "HM", "hm")["id"])
	app := env.CreateApplication(t, admin, pid, map[string]any{"name": "Media", "type": "image", "build_type": "image", "source_image": "busybox:latest"})
	base := fmt.Sprintf("/api/projects/%s/applications/%s/host-mounts", pid, extractID(app["id"]))

	resp := env.DoRequest(t, "POST", base, hm("/mnt/media", "/media"), testutil.AuthHeader(admin))
	require.Equal(t, http.StatusCreated, resp.StatusCode)
	require.Equal(t, true, testutil.ReadJSON(t, resp)["read_only"], "read_only defaults to true")

	resp = env.DoRequest(t, "POST", base, map[string]any{"host_path": "/srv/photos", "mount_path": "/photos", "read_only": false}, testutil.AuthHeader(admin))
	require.Equal(t, http.StatusCreated, resp.StatusCode)
	require.Equal(t, false, testutil.ReadJSON(t, resp)["read_only"])

	var n int
	require.Eventually(t, func() bool {
		err := env.Pool.QueryRow(context.Background(), `SELECT count(*) FROM audit_logs WHERE action='application.host_mount.create' AND details->>'host_path'='/mnt/media' AND details->>'read_only'='true'`).Scan(&n)
		return err == nil && n == 1
	}, 2*time.Second, 20*time.Millisecond)
}

func TestHostMounts_RejectsBadAndProtectedPaths(t *testing.T) {
	f := newHMFixture(t)
	bad := []string{
		"relative/x", "/a/../b", "/a/./b", "/a//b", "/a/b/", "/a:b", "/a,b",
		"/", "/proc", "/proc/1", "/sys", "/dev", "/boot", "/etc", "/etc/ssh", "/run", "/var/run",
		"/var/run/docker.sock", "/var/lib/docker", "/var/lib/docker/volumes", "/var/lib/containerd",
		"/usr", "/usr/bin", "/bin", "/sbin", "/lib", "/lib64", "/root", "/root/.ssh",
		"/opt/belune", "/opt/belune/.env",
		"/var", "/opt", // ancestors of protected paths
	}
	for i, p := range bad {
		code, body := f.post(t, f.admin, hm(p, fmt.Sprintf("/m%d", i)))
		require.Equal(t, http.StatusBadRequest, code, "%q -> %v", p, body)
	}
	for i, p := range []string{"/etcetera", "/opt/belune-media"} {
		code, body := f.post(t, f.admin, hm(p, fmt.Sprintf("/ok%d", i)))
		require.Equal(t, http.StatusCreated, code, "%q -> %v", p, body)
	}
	code, _ := f.post(t, f.admin, hm("/mnt/x", "/proc"))
	require.Equal(t, http.StatusBadRequest, code, "reserved container paths stay reserved")
}

func TestHostMounts_ContainerPathClashesAre409(t *testing.T) {
	f := newHMFixture(t)
	vol := env.DoRequest(t, "POST", fmt.Sprintf("/api/projects/%s/applications/%s/volumes", f.projectID, f.appID),
		map[string]any{"name": "data", "mount_path": "/data"}, testutil.AuthHeader(f.admin))
	require.Equal(t, http.StatusCreated, vol.StatusCode)
	_ = vol.Body.Close()
	fm := env.DoRequest(t, "POST", fmt.Sprintf("/api/projects/%s/applications/%s/file-mounts", f.projectID, f.appID),
		map[string]any{"mount_path": "/etc/app.conf", "content": "x"}, testutil.AuthHeader(f.admin))
	require.Equal(t, http.StatusCreated, fm.StatusCode)
	_ = fm.Body.Close()
	code, _ := f.post(t, f.admin, hm("/mnt/a", "/first"))
	require.Equal(t, http.StatusCreated, code)

	for _, mp := range []string{"/data", "/etc/app.conf", "/first"} {
		code, body := f.post(t, f.admin, hm("/mnt/b", mp))
		require.Equal(t, http.StatusConflict, code, "%s -> %v", mp, body)
	}
}

func TestHostMounts_ReplicaRules(t *testing.T) {
	f := newHMFixture(t)
	pt := fmt.Sprintf("/api/projects/%s/applications/%s/process-types", f.projectID, f.appID)
	resp := env.DoRequest(t, "POST", pt, map[string]any{"name": "worker", "command": "run w"}, testutil.AuthHeader(f.admin))
	require.Equal(t, http.StatusCreated, resp.StatusCode)
	workerID := extractID(testutil.ReadJSON(t, resp)["id"])
	scale := func(n int) int {
		r := env.DoRequest(t, "PUT", pt+"/"+workerID, map[string]any{"replicas": n}, testutil.AuthHeader(f.admin))
		defer func() { _ = r.Body.Close() }()
		return r.StatusCode
	}

	// A read-only mount does not count: several replicas may share it.
	code, ro := f.post(t, f.admin, hm("/mnt/media", "/media"))
	require.Equal(t, http.StatusCreated, code)
	require.Equal(t, http.StatusOK, scale(2), "read-only host mount allows replicas")

	// Adding a read-write mount while a type already runs 2 replicas is a conflict.
	code, body := f.post(t, f.admin, map[string]any{"host_path": "/srv/rw", "mount_path": "/rw", "read_only": false})
	require.Equal(t, http.StatusConflict, code, "%v", body)

	// Back to 1: the read-write mount is fine, and then 2 replicas are refused.
	require.Equal(t, http.StatusOK, scale(1))
	code, _ = f.post(t, f.admin, map[string]any{"host_path": "/srv/rw", "mount_path": "/rw", "read_only": false})
	require.Equal(t, http.StatusCreated, code)
	require.Equal(t, http.StatusBadRequest, scale(2), "read-write host mount refuses replicas > 1")
	_ = ro
}

// Deleting the application cascades the ROW; the host directory is never touched.
func TestHostMounts_DeletingTheAppLeavesTheHostDirectory(t *testing.T) {
	f := newHMFixture(t)
	dir := t.TempDir()
	marker := dir + "/keep.txt"
	require.NoError(t, writeFile(marker, "precious"))
	// The path only needs to be a legal one; t.TempDir() lives under /var/folders or /tmp.
	code, created := f.post(t, f.admin, hm(dir, "/precious"))
	require.Equal(t, http.StatusCreated, code, "%v", created)

	resp := env.DoRequest(t, "DELETE", fmt.Sprintf("/api/projects/%s/applications/%s", f.projectID, f.appID), nil, testutil.AuthHeader(f.admin))
	require.Less(t, resp.StatusCode, 300)
	_ = resp.Body.Close()

	var n int
	require.NoError(t, env.Pool.QueryRow(context.Background(), `SELECT count(*) FROM application_host_mounts`).Scan(&n))
	require.Zero(t, n, "the row cascades with the application")
	require.FileExists(t, marker, "the host directory must survive")
}

func writeFile(p, s string) error { return os.WriteFile(p, []byte(s), 0o644) }

// A preview is an ordinary application row with parent_application_id set; the route
// takes any id, so it must refuse one itself.
func TestHostMounts_PreviewApplicationIsRefused(t *testing.T) {
	f := newHMFixture(t)
	app2 := env.CreateApplication(t, f.member, f.projectID, map[string]any{"name": "Preview", "type": "image", "build_type": "image", "source_image": "busybox:latest"})
	previewID := extractID(app2["id"])
	_, err := env.Pool.Exec(context.Background(), `UPDATE applications SET parent_application_id = $1, branch = 'feat/x' WHERE id = $2`, f.appID, previewID)
	require.NoError(t, err)

	path := fmt.Sprintf("/api/projects/%s/applications/%s/host-mounts", f.projectID, previewID)
	resp := env.DoRequest(t, "POST", path, hm("/mnt/media", "/media"), testutil.AuthHeader(f.admin))
	require.Equal(t, http.StatusBadRequest, resp.StatusCode)
	require.Contains(t, testutil.ReadJSON(t, resp)["error"], "preview")
	var n int
	require.NoError(t, env.Pool.QueryRow(context.Background(), `SELECT count(*) FROM application_host_mounts`).Scan(&n))
	require.Zero(t, n)
}
