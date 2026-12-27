package handler_test

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/belune-hq/belune/internal/handler"
	"github.com/belune-hq/belune/internal/runtime"
	"github.com/belune-hq/belune/internal/service"
	"github.com/belune-hq/belune/internal/testutil"
)

const composePlanPath = "/api/projects/import/compose/plan"

const composeStack = `
services:
  web:
    image: acme/web:1
    ports: ["8080:80"]
    cap_add: [NET_ADMIN]
    volumes: [data:/data]
volumes:
  data: {name: existing-data}
`

func planCompose(t *testing.T, token string, body any) (int, map[string]any) {
	t.Helper()
	resp := env.DoRequest(t, "POST", composePlanPath, body, testutil.AuthHeader(token))
	code := resp.StatusCode
	return code, readJSONClose(t, resp)
}

// planItem returns the status and message of one item of a plan.
func planItem(t *testing.T, plan map[string]any, id string) (string, string) {
	t.Helper()
	for _, raw := range plan["items"].([]any) {
		it := raw.(map[string]any)
		if it["id"] == id {
			return it["status"].(string), it["message"].(string)
		}
	}
	require.Failf(t, "item not found", "%s in %v", id, plan["items"])
	return "", ""
}

func composeRowCounts(t *testing.T) map[string]int {
	t.Helper()
	out := map[string]int{}
	for _, table := range []string{"projects", "applications", "databases", "application_volumes", "adopted_volumes", "audit_logs"} {
		var n int
		require.NoError(t, env.Pool.QueryRow(context.Background(), "SELECT count(*) FROM "+table).Scan(&n))
		out[table] = n
	}
	return out
}

// settledRowCounts waits for the asynchronous audit writer to go quiet.
func settledRowCounts(t *testing.T) map[string]int {
	t.Helper()
	last := composeRowCounts(t)
	for range 20 {
		time.Sleep(150 * time.Millisecond)
		now := composeRowCounts(t)
		if maps.Equal(last, now) {
			return now
		}
		last = now
	}
	require.FailNow(t, "row counts never settled")
	return nil
}

func composeVolume(t *testing.T) {
	t.Helper()
	env.Runtime.ListVolumes_ = []runtime.VolumeInfo{{Name: "existing-data"}}
	env.Runtime.InspectVolumeCalls = nil
	t.Cleanup(func() { env.Runtime.ListVolumes_, env.Runtime.InspectVolumeErr = nil, nil })
}

func TestComposePlan_RoleChangesThePlanAndNothingIsWritten(t *testing.T) {
	f := newDepsFixture(t)
	// The collision that matters is a network name, not a display name.
	resp := env.DoRequest(t, "PUT", "/api/projects/"+f.projectID+"/applications/"+f.app(t, "other")+"/network-alias",
		map[string]any{"alias": "web"}, testutil.AuthHeader(f.admin))
	require.Equal(t, http.StatusOK, resp.StatusCode, "%v", readJSONClose(t, resp))
	composeVolume(t)
	// Audit rows are written asynchronously; let the setup's land first.
	before := settledRowCounts(t)

	code, admin := planCompose(t, f.admin, map[string]any{"compose": composeStack, "project_id": f.projectID})
	require.Equal(t, http.StatusOK, code, "%v", admin)
	status, _ := planItem(t, admin, "services.web.volumes[0]")
	assert.Equal(t, "choice", status)
	status, _ = planItem(t, admin, "services.web.cap_add[0]")
	assert.Equal(t, "choice", status)
	status, message := planItem(t, admin, "services.web.name")
	assert.Equal(t, "choice", status, message)
	assert.Equal(t, []string{"existing-data"}, env.Runtime.InspectVolumeCalls)
	assert.Equal(t, "exists", admin["volumes"].([]any)[0].(map[string]any)["state"])

	code, member := planCompose(t, f.member, map[string]any{"compose": composeStack, "project_id": f.projectID})
	require.Equal(t, http.StatusOK, code, "%v", member)
	status, message = planItem(t, member, "services.web.volumes[0]")
	assert.Equal(t, "refused", status)
	assert.Contains(t, message, "an admin must adopt it")
	status, _ = planItem(t, member, "services.web.cap_add[0]")
	assert.Equal(t, "refused", status)
	assert.Equal(t, true, member["blocking"])

	// Into a new project: no project_id, nothing to collide with.
	code, fresh := planCompose(t, f.member, map[string]any{"compose": composeStack, "project_name": "My Stack"})
	require.Equal(t, http.StatusOK, code, "%v", fresh)
	assert.Equal(t, "mystack", fresh["project_name"])

	assert.Equal(t, before, settledRowCounts(t), "planning must write nothing")
}

func TestComposePlan_SeesClaimsAndPublishedPorts(t *testing.T) {
	f := newDepsFixture(t)
	a := f.app(t, "owner")
	composeVolume(t)
	ctx := context.Background()
	_, err := env.Pool.Exec(ctx, `INSERT INTO adopted_volumes (name) VALUES ('existing-data')`)
	require.NoError(t, err)

	// A claim whose application is gone is adoptable again, as AdoptVolume allows.
	code, plan := planCompose(t, f.admin, map[string]any{"compose": composeStack})
	require.Equal(t, http.StatusOK, code, "%v", plan)
	status, _ := planItem(t, plan, "services.web.volumes[0]")
	require.Equal(t, "choice", status)

	_, err = env.Pool.Exec(ctx, `INSERT INTO application_volumes (application_id, name, mount_path, external_name) VALUES ($1, 'data', '/data', 'existing-data')`, a)
	require.NoError(t, err)
	_, err = env.Pool.Exec(ctx, `INSERT INTO application_ports (application_id, protocol, host_port, container_port) VALUES ($1, 'udp', 5000, 5000)`, a)
	require.NoError(t, err)

	code, plan = planCompose(t, f.admin, map[string]any{"compose": composeStack})
	require.Equal(t, http.StatusOK, code, "%v", plan)
	status, message := planItem(t, plan, "services.web.volumes[0]")
	assert.Equal(t, "refused", status)
	assert.Contains(t, message, "owner")

	code, plan = planCompose(t, f.admin, map[string]any{"compose": "services:\n  x:\n    image: a/b:1\n    ports: [\"5000:5000/udp\"]\n"})
	require.Equal(t, http.StatusOK, code, "%v", plan)
	_, message = planItem(t, plan, "services.x.ports[0]")
	assert.Contains(t, message, "already published")
}

func TestComposePlan_Errors(t *testing.T) {
	f := newDepsFixture(t)
	composeVolume(t)
	_, outsider := createMember(t, f.admin, "compose-outsider@test.com")

	code, body := planCompose(t, outsider, map[string]any{"compose": composeStack, "project_id": f.projectID})
	assert.Equal(t, http.StatusNotFound, code, "%v", body)
	code, _ = planCompose(t, f.admin, map[string]any{"compose": composeStack, "project_id": "00000000-0000-0000-0000-000000000001"})
	assert.Equal(t, http.StatusNotFound, code)

	for name, req := range map[string]map[string]any{
		"empty":      {"compose": ""},
		"unparsable": {"compose": "services:\n  x:\n   image: [\n"},
		"include":    {"compose": "include: [/etc/passwd]\nservices:\n  x:\n    image: a/b:1\n"},
		"too large":  {"compose": "services: {}\n#" + strings.Repeat("x", 1<<20)},
	} {
		code, body = planCompose(t, f.member, req)
		assert.Equal(t, http.StatusBadRequest, code, "%s: %v", name, body)
		assert.NotEmpty(t, body["error"], name)
	}

	env.Runtime.InspectVolumeErr = errors.New("docker is down")
	code, body = planCompose(t, f.admin, map[string]any{"compose": composeStack})
	assert.Equal(t, http.StatusServiceUnavailable, code, "%v", body)

	resp := env.DoRequest(t, "POST", composePlanPath, map[string]any{"compose": composeStack}, nil)
	defer func() { _ = resp.Body.Close() }()
	assert.Equal(t, http.StatusUnauthorized, resp.StatusCode)
}

// The project is named in the body, so route middleware cannot apply the pin.
func TestComposePlan_PinnedToken(t *testing.T) {
	f := newDepsFixture(t)
	composeVolume(t)
	other := extractID(env.CreateProject(t, f.admin, "Other", "other")["id"])

	resp := env.DoRequest(t, "POST", "/api/tokens", map[string]any{
		"name": "pinned", "scopes": service.AllScopes, "project_ids": []string{f.projectID},
	}, testutil.AuthHeader(f.admin))
	require.Equal(t, http.StatusCreated, resp.StatusCode)
	token := testutil.ReadJSON(t, resp)["token"].(string)

	code, body := planCompose(t, token, map[string]any{"compose": composeStack, "project_id": f.projectID})
	assert.Equal(t, http.StatusOK, code, "%v", body)
	code, body = planCompose(t, token, map[string]any{"compose": composeStack, "project_id": other})
	assert.Equal(t, http.StatusNotFound, code, "%v", body)
	code, body = planCompose(t, token, map[string]any{"compose": composeStack})
	assert.Equal(t, http.StatusForbidden, code, "%v", body)
}

// Network aliases need Docker 28 (API 1.48); below it they are only a warning.
func TestComposePlan_OldDockerHasNoAliases(t *testing.T) {
	f := newDepsFixture(t)
	composeVolume(t)
	env.Runtime.DaemonAPIVersion_ = "1.47"
	t.Cleanup(func() { env.Runtime.DaemonAPIVersion_ = "" })

	code, plan := planCompose(t, f.admin, map[string]any{"compose": composeStack})
	require.Equal(t, http.StatusOK, code, "%v", plan)
	status, message := planItem(t, plan, "services.web.network_alias")
	assert.Equal(t, "warning", status)
	assert.Contains(t, message, "older than 28")
}

// A volume name is put into the Docker API path, so a crafted one is never sent.
func TestComposePlan_BadVolumeNameIsNotProbed(t *testing.T) {
	f := newDepsFixture(t)
	composeVolume(t)

	for _, name := range []string{"../version", "x/../../version", "a b", "-x"} {
		env.Runtime.InspectVolumeCalls = nil
		code, plan := planCompose(t, f.member, map[string]any{
			"compose": "services:\n  x:\n    image: a/b:1\n    volumes: [data:/d]\nvolumes:\n  data: {name: '" + name + "'}\n",
		})
		require.Equal(t, http.StatusOK, code, "%s: %v", name, plan)
		assert.Empty(t, env.Runtime.InspectVolumeCalls, name)
		status, message := planItem(t, plan, "services.x.volumes[0]")
		assert.Equal(t, "refused", status, name)
		assert.Contains(t, message, "not a valid Docker volume name", name)
	}
}

// The owner of a claimed volume is not named to a member importing elsewhere.
func TestComposePlan_ClaimInAnotherProjectIsNotNamed(t *testing.T) {
	f := newDepsFixture(t)
	composeVolume(t)
	other := extractID(env.CreateProject(t, f.admin, "Other", "other")["id"])
	owner := f.appIn(t, other, f.admin, "hidden-owner")
	ctx := context.Background()
	_, err := env.Pool.Exec(ctx, `INSERT INTO adopted_volumes (name) VALUES ('existing-data')`)
	require.NoError(t, err)
	_, err = env.Pool.Exec(ctx, `INSERT INTO application_volumes (application_id, name, mount_path, external_name) VALUES ($1, 'data', '/data', 'existing-data')`, owner)
	require.NoError(t, err)

	code, plan := planCompose(t, f.member, map[string]any{"compose": composeStack, "project_id": f.projectID})
	require.Equal(t, http.StatusOK, code, "%v", plan)
	status, message := planItem(t, plan, "services.web.volumes[0]")
	assert.Equal(t, "refused", status)
	assert.Contains(t, message, "another application")
	assert.NotContains(t, fmt.Sprint(plan), "hidden-owner")
}

func TestComposePlan_ConcurrencyLimit(t *testing.T) {
	f := newDepsFixture(t)
	composeVolume(t)

	release := handler.FillComposeSlots()
	code, body := planCompose(t, f.member, map[string]any{"compose": composeStack})
	release()
	require.Equal(t, http.StatusTooManyRequests, code, "%v", body)
	assert.Contains(t, body["error"], "try again")

	code, body = planCompose(t, f.member, map[string]any{"compose": composeStack})
	require.Equal(t, http.StatusOK, code, "%v", body)
	// A refused file gives its slot back too.
	for range 40 {
		code, _ = planCompose(t, f.member, map[string]any{"compose": "services: {}"})
		require.Equal(t, http.StatusBadRequest, code)
	}
}

// Choices add a preview; the offered plan and its digest do not move.
func TestComposePlan_ResolvedPreview(t *testing.T) {
	f := newDepsFixture(t)
	compose := "services:\n  web:\n    image: a/b:1\n    ports: [\"5432:5432\", \"6000:6000\"]\n"
	body := map[string]any{"compose": compose, "project_name": "p"}

	code, offered := planCompose(t, f.admin, body)
	require.Equal(t, http.StatusOK, code, "%v", offered)
	assert.NotContains(t, offered, "resolved")
	assert.Equal(t, false, offered["blocking"])

	body["choices"] = map[string]string{}
	code, defaults := planCompose(t, f.admin, body)
	require.Equal(t, http.StatusOK, code, "%v", defaults)
	assert.Equal(t, []any{}, defaults["resolved"].(map[string]any)["refusals"])

	// "public" without an allowlist is refused only once it is chosen.
	body["choices"] = map[string]string{"services.web.ports[0]": "public"}
	code, public := planCompose(t, f.admin, body)
	require.Equal(t, http.StatusOK, code, "%v", public)
	resolved := public["resolved"].(map[string]any)
	assert.Equal(t, true, resolved["blocking"])
	require.NotEmpty(t, resolved["refusals"])
	assert.Contains(t, resolved["refusals"].([]any)[0].(map[string]any)["message"], "allowlist")
	delete(public, "resolved")
	assert.Equal(t, offered, public, "the offered plan and digest must not move")

	body["allowlists"] = map[string][]string{"services.web.ports[0]": {"203.0.113.0/24"}}
	code, allowed := planCompose(t, f.admin, body)
	require.Equal(t, http.StatusOK, code, "%v", allowed)
	assert.Equal(t, false, allowed["resolved"].(map[string]any)["blocking"])
	assert.Equal(t, offered["digest"], allowed["digest"])

	body["choices"] = map[string]string{"services.web.ports[0]": "nonsense"}
	code, bad := planCompose(t, f.admin, body)
	assert.Equal(t, http.StatusBadRequest, code, "%v", bad)
}

// The preview is planned as the caller, never as an admin.
func TestComposePlan_ResolvedPreviewUsesTheCallersRole(t *testing.T) {
	f := newDepsFixture(t)
	body := map[string]any{
		"compose":      "services:\n  web:\n    image: a/b:1\n    cap_add: [NET_ADMIN]\n",
		"project_name": "p",
		"choices":      map[string]string{},
	}

	code, admin := planCompose(t, f.admin, body)
	require.Equal(t, http.StatusOK, code, "%v", admin)
	assert.Equal(t, false, admin["resolved"].(map[string]any)["blocking"])

	code, member := planCompose(t, f.member, body)
	require.Equal(t, http.StatusOK, code, "%v", member)
	resolved := member["resolved"].(map[string]any)
	assert.Equal(t, true, resolved["blocking"])
	require.NotEmpty(t, resolved["refusals"])
	assert.Equal(t, "services.web.cap_add[0]", resolved["refusals"].([]any)[0].(map[string]any)["id"])

	// An answer only an admin is offered is not one of a member's options.
	body["choices"] = map[string]string{"services.web.cap_add[0]": "grant"}
	code, refused := planCompose(t, f.member, body)
	assert.Equal(t, http.StatusBadRequest, code, "%v", refused)
}
