package handler_test

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/belune-hq/belune/internal/service"
	"github.com/belune-hq/belune/internal/testutil"
)

const composeApplyPath = "/api/projects/import/compose/apply"

const applyStack = `
services:
  db:
    image: postgres:16
    environment: {POSTGRES_PASSWORD: canary-db-password}
  app:
    image: acme/web:1
    command: ["serve", "--port", "80"]
    environment: {API_TOKEN: canary-api-token, DB_HOST: db}
    ports: ["8080:80"]
    depends_on:
      db: {condition: service_started}
      migrate: {condition: service_completed_successfully}
  migrate:
    image: acme/web:1
    entrypoint: []
    command: ["migrate"]
    depends_on: [db]
  sidecar:
    image: acme/side:1
    network_mode: service:app
`

// importTables is everything an import writes.
var importTables = []string{
	"projects", "applications", "databases", "application_process_types", "env_vars", "application_volumes",
	"adopted_volumes", "application_file_mounts", "application_host_mounts", "application_ports", "domains",
	"project_network_aliases", "application_dependencies",
}

func importRows(t *testing.T) map[string]int {
	t.Helper()
	out := map[string]int{}
	for _, table := range importTables {
		var n int
		require.NoError(t, env.Pool.QueryRow(context.Background(), "SELECT count(*) FROM "+table).Scan(&n))
		out[table] = n
	}
	return out
}

func newApplyFixture(t *testing.T) depsFixture {
	t.Helper()
	f := newDepsFixture(t)
	env.Asynq.Tasks = nil
	t.Cleanup(func() { env.Asynq.Tasks, env.Asynq.EnqueueErr, env.Asynq.EnqueueTypeErr = nil, nil, nil })
	return f
}

// applyBody plans req and returns the apply request for what was planned.
func applyBody(t *testing.T, token string, req map[string]any, choices map[string]string) map[string]any {
	t.Helper()
	code, plan := planCompose(t, token, req)
	require.Equal(t, http.StatusOK, code, "%v", plan)
	out := maps.Clone(req)
	out["plan_digest"] = plan["digest"]
	if choices != nil {
		out["choices"] = choices
	}
	return out
}

func applyCompose(t *testing.T, token string, body any) (int, map[string]any) {
	t.Helper()
	resp := env.DoRequest(t, "POST", composeApplyPath, body, testutil.AuthHeader(token))
	code := resp.StatusCode
	return code, readJSONClose(t, resp)
}

// refused asserts an apply that wrote and queued nothing.
func refusedApply(t *testing.T, token string, body any, status int, message string) {
	t.Helper()
	before := importRows(t)
	env.Asynq.Tasks = nil
	code, out := applyCompose(t, token, body)
	assert.Equal(t, status, code, "%v", out)
	assert.Contains(t, out["error"], message)
	assert.Equal(t, before, importRows(t), "a refused import must write nothing")
	assert.Empty(t, env.Asynq.Tasks, "a refused import must queue nothing")
}

func queryStrings(t *testing.T, sql string, args ...any) []string {
	t.Helper()
	rows, err := env.Pool.Query(context.Background(), sql, args...)
	require.NoError(t, err)
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var s string
		require.NoError(t, rows.Scan(&s))
		out = append(out, s)
	}
	require.NoError(t, rows.Err())
	return out
}

func taskTypes() []string {
	var out []string
	for _, task := range env.Asynq.Tasks {
		out = append(out, task.TypeName)
	}
	return out
}

// auditedEnv swaps the shared server for one with an audit writer, for one test.
func auditedEnv(t *testing.T) {
	t.Helper()
	shared := env
	auditSvc := service.NewAuditService(shared.Queries)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { auditSvc.Run(ctx); close(done) }()
	env = testutil.SetupTestServer(shared.Pool, shared.Queries, auditSvc)
	t.Cleanup(func() {
		env.Server.Close()
		_ = env.Redis.Close()
		env.RedisSrv.Close()
		env = shared
		cancel()
		<-done
	})
}

func TestComposeApply_WritesThePlan(t *testing.T) {
	auditedEnv(t)
	f := newApplyFixture(t)
	req := map[string]any{"compose": applyStack, "project_name": "My Stack"}
	code, out := applyCompose(t, f.member, applyBody(t, f.member, req, nil))
	require.Equal(t, http.StatusCreated, code, "%v", out)
	assert.Equal(t, true, out["deploy_scheduled"])
	projectID := out["project_id"].(string)

	services := func(key string) []string {
		var names []string
		for _, raw := range out[key].([]any) {
			names = append(names, raw.(map[string]any)["service"].(string))
		}
		return names
	}
	assert.Equal(t, []string{"db"}, services("databases"))
	require.ElementsMatch(t, []string{"app", "migrate", "sidecar"}, services("applications"))
	assert.Equal(t, "sidecar", services("applications")[2], "network parents come first")

	assert.Equal(t, []string{"postgres"}, queryStrings(t, `SELECT type FROM databases WHERE project_id=$1`, projectID))
	assert.Equal(t, []string{
		"app|null|{serve,--port,80}|service|80",
		"migrate|{}|{migrate}|job|",
		"sidecar|null|null|service|",
	}, queryStrings(t, `SELECT concat_ws('|', a.name, COALESCE(p.exec_entrypoint::text,'null'),
		COALESCE(p.exec_args::text,'null'), a.run_mode, COALESCE(a.container_port::text,''))
		FROM applications a JOIN application_process_types p ON p.application_id=a.id AND p.routable
		WHERE a.project_id=$1 ORDER BY a.name`, projectID))
	assert.Equal(t, []string{"", "", ""}, queryStrings(t, `SELECT p.command FROM application_process_types p`), "never the shell form")
	assert.Equal(t, []string{"app"}, queryStrings(t, `SELECT p.name FROM applications c JOIN applications p ON p.id=c.network_parent_id`))
	assert.Equal(t, []string{"app", "db", "migrate"}, queryStrings(t, `SELECT alias FROM project_network_aliases ORDER BY alias`))
	assert.Equal(t, []string{"app>database db", "app>application migrate", "migrate>database db"},
		queryStrings(t, dependencyRows))

	for _, table := range []string{"applications", "databases"} {
		for _, source := range queryStrings(t, `SELECT concat_ws('|', source_kind, source_ref) FROM `+table+` WHERE project_id=$1`, projectID) {
			assert.Regexp(t, `^compose-import\|mystack@sha256:[0-9a-f]{12}$`, source)
		}
	}

	require.Equal(t, []string{"provision_db", "template:finalize"}, taskTypes())
	finalize := string(env.Asynq.Tasks[1].Payload)
	ids := []string{}
	for _, raw := range out["applications"].([]any) {
		ids = append(ids, raw.(map[string]any)["id"].(string))
	}
	assert.Contains(t, finalize, `"app_ids":["`+strings.Join(ids, `","`)+`"]`)

	var audit []string
	t.Cleanup(func() {
		if t.Failed() {
			t.Log(queryStrings(t, `SELECT action || ' ' || COALESCE(details::text,'') FROM audit_logs`))
		}
	})
	require.Eventually(t, func() bool {
		audit = queryStrings(t, `SELECT details::text FROM audit_logs WHERE action='compose_import'`)
		return len(audit) == 1
	}, 3*time.Second, 50*time.Millisecond)
	assert.Contains(t, audit[0], `"applications": 3`)
	assert.NotContains(t, audit[0], "canary")
	assert.NotContains(t, audit[0], "API_TOKEN")
}

const dependencyRows = `SELECT a.name || '>' || CASE WHEN d.depends_on_database_id IS NOT NULL
		THEN 'database ' || db.name ELSE 'application ' || t.name END
	FROM application_dependencies d
	JOIN applications a ON a.id = d.application_id
	LEFT JOIN applications t ON t.id = d.depends_on_application_id
	LEFT JOIN databases db ON db.id = d.depends_on_database_id
	ORDER BY a.name, t.name NULLS FIRST`

// The chosen answer is what is written, and a dependency follows it.
func TestComposeApply_AppliesTheChoices(t *testing.T) {
	f := newApplyFixture(t)
	req := map[string]any{"compose": applyStack, "project_id": f.projectID}
	code, out := applyCompose(t, f.member, applyBody(t, f.member, req, map[string]string{
		"services.db.database": "application",
	}))
	require.Equal(t, http.StatusCreated, code, "%v", out)
	assert.Empty(t, out["databases"])
	assert.Len(t, out["applications"], 4)
	assert.Equal(t, []string{"app>application db", "app>application migrate", "migrate>application db"},
		queryStrings(t, dependencyRows))
	assert.Equal(t, []string{"template:finalize"}, taskTypes())
}

func TestComposeApply_RefusesChoicesItDidNotOffer(t *testing.T) {
	f := newApplyFixture(t)
	req := map[string]any{"compose": applyStack, "project_name": "p"}
	for _, tc := range []struct{ id, option, message string }{
		{"services.app.nothing", "skip", "no such item"},
		{"services.db.database", "sqlite", "not one of its options"},
		{"services.app.depends_on.db", "skip", "not a choice"},
	} {
		refusedApply(t, f.admin, applyBody(t, f.admin, req, map[string]string{tc.id: tc.option}), http.StatusBadRequest, tc.message)
	}
}

const hostStack = `
services:
  web:
    image: acme/web:1
    volumes: ["/srv/media:/media"]
`

// A member never reaches an admin-only grant: not by default, not by asking.
func TestComposeApply_Member(t *testing.T) {
	f := newApplyFixture(t)
	composeVolume(t)
	req := map[string]any{"compose": "services:\n  x:\n    image: a/b:1\n    volumes: [data:/d]\nvolumes:\n  data: {name: existing-data}\n", "project_name": "p"}
	refusedApply(t, f.member, applyBody(t, f.member, req, nil), http.StatusBadRequest, "existing-data")

	req = map[string]any{"compose": hostStack, "project_name": "p"}
	refusedApply(t, f.member, applyBody(t, f.member, req, map[string]string{"services.web.volumes[0]": "host_path"}),
		http.StatusBadRequest, "not one of its options")

	// A refusal in an included service blocks; leaving the service out does not.
	blocked := "services:\n  web:\n    image: a/b:1\n  bad:\n    image: a/c:1\n    privileged: true\n"
	req = map[string]any{"compose": blocked, "project_name": "p"}
	refusedApply(t, f.member, applyBody(t, f.member, req, nil), http.StatusBadRequest, "bad:")
	code, out := applyCompose(t, f.member, applyBody(t, f.member, req, map[string]string{"services.bad.include": "leave_out"}))
	require.Equal(t, http.StatusCreated, code, "%v", out)
	assert.Len(t, out["applications"], 1)
}

func TestComposeApply_ServerChangedSinceThePlan(t *testing.T) {
	f := newApplyFixture(t)
	composeVolume(t)
	env.Runtime.ListVolumes_ = nil
	env.Runtime.InspectVolumeErr = nil
	req := map[string]any{"compose": composeStack, "project_name": "p"}
	body := applyBody(t, f.admin, req, nil)
	composeVolume(t)
	refusedApply(t, f.admin, body, http.StatusConflict, "review it again")
}

// A failure on a later service, after earlier ones are written, leaves nothing.
func TestComposeApply_IsAllOrNothing(t *testing.T) {
	f := newApplyFixture(t)
	other := f.app(t, "owner")
	resp := env.DoRequest(t, "POST", "/api/projects/"+f.projectID+"/applications/"+other+"/domains",
		map[string]any{"hostname": "taken.example.com"}, testutil.AuthHeader(f.admin))
	require.Equal(t, http.StatusCreated, resp.StatusCode, "%v", readJSONClose(t, resp))

	compose := `
services:
  db: {image: "postgres:16", environment: {POSTGRES_PASSWORD: x}}
  a:
    image: acme/web:1
    environment: {K: v}
  b: {image: "acme/web:1"}
  c:
    image: acme/web:1
    ports: ["8081:80"]
    labels: ["traefik.enable=true", "traefik.http.routers.c.rule=Host(` + "`taken.example.com`" + `)"]
`
	req := map[string]any{"compose": compose, "project_name": "p"}
	refusedApply(t, f.admin, applyBody(t, f.admin, req, nil), http.StatusConflict, `service "c"`)
}

func TestComposeApply_AdminGrantsNeedASession(t *testing.T) {
	// One case per grant that has an admin + session route of its own.
	for name, tc := range map[string]struct {
		service string
		choices map[string]string
		written string
	}{
		"host mount":     {`volumes: ["/srv/media:/media"]`, nil, "application_host_mounts"},
		"port":           {`ports: ["5432:5432", "6379:6379"]`, nil, "application_ports"},
		"capability":     {`cap_add: [NET_ADMIN]`, map[string]string{"services.x.cap_add[0]": "grant"}, ""},
		"device":         {`devices: ["/dev/net/tun:/dev/net/tun"]`, map[string]string{"services.x.devices[0]": "grant"}, ""},
		"adopted volume": {"volumes: [data:/d]\nvolumes:\n  data: {name: existing-data}", nil, "adopted_volumes"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newApplyFixture(t)
			composeVolume(t)
			resp := env.DoRequest(t, "POST", "/api/tokens", map[string]any{"name": "pat", "scopes": service.AllScopes}, testutil.AuthHeader(f.admin))
			require.Equal(t, http.StatusCreated, resp.StatusCode)
			pat := testutil.ReadJSON(t, resp)["token"].(string)

			req := map[string]any{"compose": "services:\n  x:\n    image: a/b:1\n    " + tc.service + "\n", "project_name": "p"}
			body := applyBody(t, pat, req, tc.choices)
			refusedApply(t, pat, body, http.StatusForbidden, "signed-in session")
			code, out := applyCompose(t, f.admin, body)
			require.Equal(t, http.StatusCreated, code, "%v", out)
			if tc.written != "" {
				assert.Positive(t, importRows(t)[tc.written])
			}
		})
	}
}

// A token may import what needs no admin grant.
func TestComposeApply_TokenWithoutAdminGrants(t *testing.T) {
	f := newApplyFixture(t)
	resp := env.DoRequest(t, "POST", "/api/tokens", map[string]any{"name": "pat", "scopes": service.AllScopes}, testutil.AuthHeader(f.admin))
	require.Equal(t, http.StatusCreated, resp.StatusCode)
	pat := testutil.ReadJSON(t, resp)["token"].(string)
	req := map[string]any{"compose": "services:\n  x: {image: \"a/b:1\"}\n", "project_name": "q"}
	code, out := applyCompose(t, pat, applyBody(t, pat, req, nil))
	require.Equal(t, http.StatusCreated, code, "%v", out)
}

func TestComposeApply_PinnedToken(t *testing.T) {
	f := newApplyFixture(t)
	other := extractID(env.CreateProject(t, f.admin, "Other", "other")["id"])
	resp := env.DoRequest(t, "POST", "/api/tokens", map[string]any{
		"name": "pinned", "scopes": service.AllScopes, "project_ids": []string{f.projectID},
	}, testutil.AuthHeader(f.admin))
	require.Equal(t, http.StatusCreated, resp.StatusCode)
	token := testutil.ReadJSON(t, resp)["token"].(string)

	body := map[string]any{"compose": "services:\n  x: {image: \"a/b:1\"}\n", "plan_digest": "x"}
	body["project_id"] = other
	refusedApply(t, token, body, http.StatusNotFound, "project not found")
	delete(body, "project_id")
	refusedApply(t, token, body, http.StatusForbidden, "access denied")
}

func TestComposeApply_AdoptsAndPublishes(t *testing.T) {
	f := newApplyFixture(t)
	composeVolume(t)
	compose := `
services:
  web:
    image: acme/web:1
    ports: ["8080:80", "5432:5432"]
    cap_add: [NET_ADMIN]
    volumes: [data:/data]
volumes:
  data: {name: existing-data}
`
	req := map[string]any{"compose": compose, "project_name": "p"}
	code, out := applyCompose(t, f.admin, applyBody(t, f.admin, req, map[string]string{
		"services.web.cap_add[0]": "grant", "services.web.ports[0]": "http",
	}))
	require.Equal(t, http.StatusCreated, code, "%v", out)
	assert.Equal(t, []string{"existing-data"}, queryStrings(t, `SELECT name FROM adopted_volumes`))
	assert.Equal(t, []string{"NET_ADMIN"}, queryStrings(t, `SELECT unnest(additional_capabilities) FROM applications`))
	assert.Equal(t, []string{"tcp|5432|local"}, queryStrings(t, `SELECT concat_ws('|', protocol, host_port, access) FROM application_ports`))
	assert.True(t, slices.ContainsFunc(taskTypes(), func(s string) bool { return strings.Contains(s, "port") }), "%v", taskTypes())

}

// "public" is only usable with an allowlist, which travels beside the choices.
func TestComposeApply_PublicPortNeedsAnAllowlist(t *testing.T) {
	f := newApplyFixture(t)
	req := map[string]any{"compose": "services:\n  web:\n    image: a/b:1\n    ports: [\"5432:5432\", \"6000:6000\"]\n", "project_name": "p"}
	body := applyBody(t, f.admin, req, map[string]string{"services.web.ports[0]": "public"})
	refusedApply(t, f.admin, body, http.StatusBadRequest, "allowlist")

	body["allowlists"] = map[string][]string{"services.web.ports[1]": {"203.0.113.0/24"}}
	refusedApply(t, f.admin, body, http.StatusBadRequest, "only a port answered")

	body["allowlists"] = map[string][]string{"services.web.ports[0]": {"203.0.113.0/24"}}
	code, out := applyCompose(t, f.admin, body)
	require.Equal(t, http.StatusCreated, code, "%v", out)
	assert.Equal(t, []string{"5432|public|{203.0.113.0/24}", "6000|local|{}"},
		queryStrings(t, `SELECT concat_ws('|', host_port, access, allow_cidrs::text) FROM application_ports ORDER BY host_port`))
}

// The domain is a row at apply; the first deploy writes its route.
func TestComposeApply_DomainIsRowOnly(t *testing.T) {
	f := newApplyFixture(t)
	compose := `
services:
  web:
    image: acme/web:1
    ports: ["8081:80"]
    labels: ["traefik.enable=true", "traefik.http.routers.w.rule=Host(` + "`new.example.com`" + `)"]
`
	env.Proxy.AddedRoutes = nil
	code, out := applyCompose(t, f.admin, applyBody(t, f.admin, map[string]any{"compose": compose, "project_name": "p"}, nil))
	require.Equal(t, http.StatusCreated, code, "%v", out)
	assert.Equal(t, []string{"new.example.com"}, queryStrings(t, `SELECT hostname FROM domains`))
	assert.Empty(t, env.Proxy.AddedRoutes)
}

// The import is saved even when nothing can be queued, and says which databases
// will never start.
func TestComposeApply_QueueDown(t *testing.T) {
	for name, tc := range map[string]struct {
		fail      func()
		scheduled bool
	}{
		"everything": {func() { env.Asynq.EnqueueErr = errors.New("redis is down") }, false},
		"only the deploy": {func() {
			env.Asynq.EnqueueTypeErr = map[string]error{"template:finalize": errors.New("redis is down")}
		}, true},
	} {
		t.Run(name, func(t *testing.T) {
			f := newApplyFixture(t)
			body := applyBody(t, f.admin, map[string]any{"compose": applyStack, "project_name": "p"}, nil)
			tc.fail()
			code, out := applyCompose(t, f.admin, body)
			require.Equal(t, http.StatusCreated, code, "%v", out)
			assert.Equal(t, false, out["deploy_scheduled"])
			assert.Contains(t, out["message"], "Deploy the applications by hand")
			assert.Contains(t, out["message"], "delete it and add it again")
			assert.Equal(t, tc.scheduled, out["databases"].([]any)[0].(map[string]any)["scheduled"])
			assert.NotContains(t, out["applications"].([]any)[0], "scheduled")
			assert.Equal(t, 3, importRows(t)["applications"])
		})
	}
}

// What only a chosen answer can get wrong is refused, with nothing written.
func TestComposeApply_RefusedUnderTheSelection(t *testing.T) {
	const pg = "  db:\n    image: postgres:16\n    environment: {POSTGRES_PASSWORD: x}\n"
	database := map[string]string{"services.db.database": "database"}
	for name, tc := range map[string]struct {
		compose string
		choices map[string]string
		message string
	}{
		"database that is a job": {
			pg + "  app:\n    image: a/b:1\n    depends_on:\n      db: {condition: service_completed_successfully}\n",
			database, "cannot be a managed database",
		},
		"database that is a network parent": {
			pg + "  side:\n    image: a/b:1\n    network_mode: service:db\n",
			database, "cannot be a managed database",
		},
		"mysql with a root user": {
			"  db:\n    image: mysql:8\n    environment: {MYSQL_USER: root, MYSQL_PASSWORD: x, MYSQL_ROOT_PASSWORD: y}\n",
			database, "MYSQL_USER is root",
		},
		"domain without an HTTP port": {
			"  web:\n    image: a/b:1\n    ports: [\"8081:80\"]\n" +
				"    labels: [\"traefik.enable=true\", \"traefik.http.routers.w.rule=Host(`new.example.com`)\"]\n",
			map[string]string{"services.web.ports[0]": "skip", "services.web.domains.new.example.com": "add"},
			"needs an HTTP port",
		},
		"env file not sent": {
			"  web:\n    image: a/b:1\n    env_file: [{path: ./app.env, required: true}]\n",
			nil, "was not sent",
		},
		"config file not sent": {
			"  web:\n    image: a/b:1\n    configs: [{source: c, target: /etc/app/c.conf}]\nconfigs:\n  c: {file: ./c.conf}\n",
			nil, "was not sent",
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newApplyFixture(t)
			req := map[string]any{"compose": "services:\n" + tc.compose, "project_name": "p"}
			refusedApply(t, f.admin, applyBody(t, f.admin, req, tc.choices), http.StatusBadRequest, tc.message)
		})
	}
}

// A left-out network child does not publish through the parent it would have run in.
func TestComposeApply_LeftOutChildPublishesNothing(t *testing.T) {
	f := newApplyFixture(t)
	req := map[string]any{"compose": "services:\n  app:\n    image: a/b:1\n  vpn:\n    image: a/c:1\n" +
		"    network_mode: service:app\n    ports: [\"9000:9000\", \"9001:9001\"]\n", "project_name": "p"}
	code, out := applyCompose(t, f.admin, applyBody(t, f.admin, req, map[string]string{"services.vpn.include": "leave_out"}))
	require.Equal(t, http.StatusCreated, code, "%v", out)
	assert.Len(t, out["applications"], 1)
	assert.Zero(t, importRows(t)["application_ports"])
}

func TestComposeApply_DomainTLSDisagreement(t *testing.T) {
	f := newApplyFixture(t)
	other := f.app(t, "owner")
	resp := env.DoRequest(t, "POST", "/api/projects/"+f.projectID+"/applications/"+other+"/domains",
		map[string]any{"hostname": "x.example.com", "path": "/api", "ssl_mode": "off"}, testutil.AuthHeader(f.admin))
	require.Equal(t, http.StatusCreated, resp.StatusCode, "%v", readJSONClose(t, resp))
	req := map[string]any{"compose": "services:\n  web:\n    image: a/b:1\n    ports: [\"8081:80\"]\n" +
		"    labels: [\"traefik.enable=true\", \"traefik.http.routers.w.rule=Host(`x.example.com`)\"]\n", "project_name": "p"}
	refusedApply(t, f.admin, applyBody(t, f.admin, req, nil), http.StatusBadRequest, "TLS mode")
}

func TestComposeApply_Quota(t *testing.T) {
	f := newApplyFixture(t)
	_, err := env.Pool.Exec(context.Background(),
		`INSERT INTO quotas (scope, scope_id, max_applications) VALUES ('project', $1, 1)`, f.projectID)
	require.NoError(t, err)
	req := map[string]any{"compose": applyStack, "project_id": f.projectID}
	refusedApply(t, f.admin, applyBody(t, f.admin, req, nil), http.StatusForbidden, "quota exceeded")
}

// The digest apply asks for is the same for the same file and server.
func TestComposePlan_DigestIsStable(t *testing.T) {
	f := newApplyFixture(t)
	req := map[string]any{"compose": applyStack, "project_name": "p"}
	_, first := planCompose(t, f.member, req)
	_, second := planCompose(t, f.member, req)
	assert.Regexp(t, "^[0-9a-f]{64}$", first["digest"])
	assert.Equal(t, first["digest"], second["digest"])
}

// Leaving out one of three sharers must not let the other two import with a
// volume each.
func TestComposeApply_SharedVolumeAmongThree(t *testing.T) {
	f := newApplyFixture(t)
	compose := "services:\n  one:\n    image: a/b:1\n    volumes: [data:/data]\n  two:\n    image: a/b:1\n    volumes: [data:/data]\n" +
		"  three:\n    image: a/b:1\n    volumes: [data:/data]\nvolumes:\n  data: {}\n"
	req := map[string]any{"compose": compose, "project_name": "p"}
	refusedApply(t, f.admin, applyBody(t, f.admin, req, map[string]string{"services.three.include": "leave_out"}),
		http.StatusBadRequest, "shared with")
}
