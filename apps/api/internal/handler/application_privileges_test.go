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

func (f hmFixture) putPrivileges(t *testing.T, token string, body any) (int, map[string]any) {
	t.Helper()
	resp := env.DoRequest(t, "PUT", fmt.Sprintf("/api/projects/%s/applications/%s/privileges", f.projectID, f.appID), body, testutil.AuthHeader(token))
	code := resp.StatusCode
	return code, readJSONClose(t, resp)
}

func privs(caps, devices []string) map[string]any {
	return map[string]any{"additional_capabilities": caps, "devices": devices}
}

func (f hmFixture) storedPrivileges(t *testing.T) (caps, devices []string) {
	t.Helper()
	require.NoError(t, env.Pool.QueryRow(context.Background(),
		`SELECT additional_capabilities, devices FROM applications WHERE id = $1`, f.appID).Scan(&caps, &devices))
	return caps, devices
}

func TestPrivileges_AdminSetsNormalisedAndMembersCanRead(t *testing.T) {
	f := newHMFixture(t)
	code, body := f.putPrivileges(t, f.admin, privs([]string{"cap_net_raw", "net_admin", "NET_ADMIN"}, []string{"/dev/net/tun"}))
	require.Equal(t, http.StatusOK, code, "%v", body)
	require.Equal(t, []any{"NET_ADMIN", "NET_RAW"}, body["additional_capabilities"])

	caps, devices := f.storedPrivileges(t)
	require.Equal(t, []string{"NET_ADMIN", "NET_RAW"}, caps)
	require.Equal(t, []string{"/dev/net/tun"}, devices)

	resp := env.DoRequest(t, "GET", fmt.Sprintf("/api/projects/%s/applications/%s", f.projectID, f.appID), nil, testutil.AuthHeader(f.member))
	got := readJSONClose(t, resp)
	require.Equal(t, []any{"NET_ADMIN", "NET_RAW"}, got["additional_capabilities"])
	require.Equal(t, []any{"/dev/net/tun"}, got["devices"])
	require.NotNil(t, got["config_changed_at"], "takes effect on the next deploy")

	// The member-level profile endpoint never touches these.
	resp = env.DoRequest(t, "PUT", fmt.Sprintf("/api/projects/%s/applications/%s/runtime", f.projectID, f.appID),
		map[string]any{"readonly_rootfs": false, "container_caps": "standard"}, testutil.AuthHeader(f.member))
	require.Equal(t, http.StatusOK, resp.StatusCode)
	_ = resp.Body.Close()
	caps, devices = f.storedPrivileges(t)
	require.Len(t, caps, 2)
	require.Len(t, devices, 1)

	// Empty lists clear.
	code, _ = f.putPrivileges(t, f.admin, privs([]string{}, []string{}))
	require.Equal(t, http.StatusOK, code)
	caps, devices = f.storedPrivileges(t)
	require.Empty(t, caps)
	require.Empty(t, devices)
}

func TestPrivileges_Refusals(t *testing.T) {
	f := newHMFixture(t)
	for name, tc := range map[string]struct {
		body any
		want []string
	}{
		"escape and unknown, all at once": {
			privs([]string{"SYS_ADMIN", "CAP_SYS_MODULE", "ALL", "CHOWN"}, []string{"/dev/sda"}),
			[]string{"SYS_ADMIN is refused: it can be used to escape the container", "SYS_MODULE is refused", "ALL is refused", "CHOWN", "/dev/sda"},
		},
		"ptrace":          {privs([]string{"SYS_PTRACE"}, []string{}), []string{"SYS_PTRACE is refused"}},
		"rawio":           {privs([]string{"SYS_RAWIO"}, []string{}), []string{"SYS_RAWIO is refused"}},
		"dac read search": {privs([]string{"DAC_READ_SEARCH"}, []string{}), []string{"DAC_READ_SEARCH is refused"}},
		"missing devices": {map[string]any{"additional_capabilities": []string{}}, []string{"invalid request body"}},
		"missing caps":    {map[string]any{"devices": []string{}}, []string{"invalid request body"}},
		"unknown field":   {map[string]any{"additional_capabilities": []string{}, "devices": []string{}, "x": 1}, []string{"invalid request body"}},
	} {
		t.Run(name, func(t *testing.T) {
			code, body := f.putPrivileges(t, f.admin, tc.body)
			require.Equal(t, http.StatusBadRequest, code, "%v", body)
			for _, w := range tc.want {
				require.Contains(t, fmt.Sprint(body["error"]), w)
			}
		})
	}
	caps, devices := f.storedPrivileges(t)
	require.Empty(t, caps)
	require.Empty(t, devices)
}

func TestPrivileges_MemberAndAdminPATAreRefused(t *testing.T) {
	f := newHMFixture(t)
	code, _ := f.putPrivileges(t, f.member, privs([]string{"NET_ADMIN"}, []string{}))
	require.Equal(t, http.StatusForbidden, code)

	resp := env.DoRequest(t, "POST", "/api/tokens", map[string]any{"name": "pat", "scopes": service.AllScopes}, testutil.AuthHeader(f.admin))
	require.Equal(t, http.StatusCreated, resp.StatusCode)
	pat := testutil.ReadJSON(t, resp)["token"].(string)
	code, body := f.putPrivileges(t, pat, privs([]string{"NET_ADMIN"}, []string{}))
	require.Contains(t, []int{http.StatusForbidden, http.StatusUnauthorized}, code, "%v", body)
	caps, _ := f.storedPrivileges(t)
	require.Empty(t, caps, "a leaked admin PAT must not widen a container")
}

func TestPrivileges_Audited(t *testing.T) {
	resetDB(t)
	auditSvc := service.NewAuditService(env.Queries)
	auditCtx, cancelAudit := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { auditSvc.Run(auditCtx); close(done) }()
	t.Cleanup(func() { cancelAudit(); <-done })
	env := testutil.SetupTestServer(env.Pool, env.Queries, auditSvc)
	t.Cleanup(func() { env.Server.Close(); _ = env.Redis.Close(); env.RedisSrv.Close() })
	admin := env.SetupAdmin(t, "pv-audit@test.com", "password123")
	pid := extractID(env.CreateProject(t, admin, "PV", "pv")["id"])
	app := env.CreateApplication(t, admin, pid, map[string]any{"name": "Vpn", "type": "image", "build_type": "image", "source_image": "busybox:latest"})
	resp := env.DoRequest(t, "PUT", fmt.Sprintf("/api/projects/%s/applications/%s/privileges", pid, extractID(app["id"])),
		privs([]string{"NET_ADMIN"}, []string{"/dev/net/tun"}), testutil.AuthHeader(admin))
	require.Equal(t, http.StatusOK, resp.StatusCode)
	_ = resp.Body.Close()
	require.Eventually(t, func() bool {
		var n int
		err := env.Pool.QueryRow(context.Background(), `SELECT count(*) FROM audit_logs
			WHERE action = 'application.privileges.update' AND details::text LIKE '%NET_ADMIN%' AND details::text LIKE '%/dev/net/tun%'`).Scan(&n)
		return err == nil && n == 1
	}, 2*time.Second, 20*time.Millisecond)
}
