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

type depsFixture struct {
	admin, member, projectID string
}

func newDepsFixture(t *testing.T) depsFixture {
	t.Helper()
	resetDB(t)
	admin := env.SetupAdmin(t, "deps-admin@test.com", "password123")
	_, member := createMember(t, admin, "deps-member@test.com")
	pid := extractID(env.CreateProject(t, member, "Deps", "deps")["id"])
	return depsFixture{admin: admin, member: member, projectID: pid}
}

func (f depsFixture) app(t *testing.T, name string) string {
	t.Helper()
	return f.appIn(t, f.projectID, f.member, name)
}

func (f depsFixture) appIn(t *testing.T, projectID, token, name string) string {
	t.Helper()
	a := env.CreateApplication(t, token, projectID, map[string]any{"name": name, "type": "image", "build_type": "image", "source_image": "busybox:latest"})
	return extractID(a["id"])
}

func (f depsFixture) path(appID string) string {
	return fmt.Sprintf("/api/projects/%s/applications/%s/dependencies", f.projectID, appID)
}

func (f depsFixture) put(t *testing.T, token, appID string, body any) (int, map[string]any) {
	t.Helper()
	resp := env.DoRequest(t, "PUT", f.path(appID), body, testutil.AuthHeader(token))
	code := resp.StatusCode
	return code, readJSONClose(t, resp)
}

func (f depsFixture) get(t *testing.T, token, appID string) (int, map[string]any) {
	t.Helper()
	resp := env.DoRequest(t, "GET", f.path(appID), nil, testutil.AuthHeader(token))
	code := resp.StatusCode
	return code, readJSONClose(t, resp)
}

func appDep(id string) map[string]any { return map[string]any{"kind": "application", "target_id": id} }
func dbDep(id string) map[string]any  { return map[string]any{"kind": "database", "target_id": id} }

func deps(items ...map[string]any) map[string]any {
	if items == nil {
		items = []map[string]any{}
	}
	return map[string]any{"dependencies": items, "timeout_seconds": nil}
}

func TestDependencies_EmptyByDefaultAndMemberCanWrite(t *testing.T) {
	f := newDepsFixture(t)
	a := f.app(t, "api")
	code, body := f.get(t, f.member, a)
	require.Equal(t, http.StatusOK, code)
	require.Empty(t, body["dependencies"])
	require.Empty(t, body["dependents"])
	require.EqualValues(t, 300, body["timeout_seconds"], "the default is reported, not null")

	// Member-level: a dependency only orders a deploy, it grants nothing.
	b := f.app(t, "db-migrate")
	code, body = f.put(t, f.member, a, deps(appDep(b)))
	require.Equal(t, http.StatusOK, code, "%v", body)
	list := body["dependencies"].([]any)
	require.Len(t, list, 1)
	require.Equal(t, "db-migrate", list[0].(map[string]any)["name"])
	require.Equal(t, "ready", list[0].(map[string]any)["condition"])
	require.Equal(t, "application", list[0].(map[string]any)["kind"])

	// The target sees the dependent.
	_, tb := f.get(t, f.member, b)
	dependents := tb["dependents"].([]any)
	require.Len(t, dependents, 1)
	require.Equal(t, "api", dependents[0].(map[string]any)["name"])
}

func TestDependencies_PutReplacesTheWholeList(t *testing.T) {
	f := newDepsFixture(t)
	a, b, c := f.app(t, "a"), f.app(t, "b"), f.app(t, "c")
	dbID := seedDatabaseRow(t, f.projectID, "pg")

	code, _ := f.put(t, f.member, a, deps(appDep(b), dbDep(dbID)))
	require.Equal(t, http.StatusOK, code)
	code, body := f.put(t, f.member, a, map[string]any{"dependencies": []any{appDep(c)}, "timeout_seconds": 120})
	require.Equal(t, http.StatusOK, code)
	list := body["dependencies"].([]any)
	require.Len(t, list, 1, "a replace, not a merge")
	require.Equal(t, "c", list[0].(map[string]any)["name"])
	require.EqualValues(t, 120, body["timeout_seconds"])

	// null puts the default back; an empty list clears.
	code, body = f.put(t, f.member, a, deps())
	require.Equal(t, http.StatusOK, code)
	require.Empty(t, body["dependencies"])
	require.EqualValues(t, 300, body["timeout_seconds"])
}

func TestDependencies_DatabaseTargetIsReady(t *testing.T) {
	f := newDepsFixture(t)
	a := f.app(t, "a")
	dbID := seedDatabaseRow(t, f.projectID, "pg")
	code, body := f.put(t, f.member, a, deps(dbDep(dbID)))
	require.Equal(t, http.StatusOK, code, "%v", body)
	d := body["dependencies"].([]any)[0].(map[string]any)
	require.Equal(t, "database", d["kind"])
	require.Equal(t, "ready", d["condition"])
}

func TestDependencies_ConditionIsDerivedFromTheTarget(t *testing.T) {
	f := newDepsFixture(t)
	a, job := f.app(t, "web"), f.app(t, "migrate")
	_, err := env.Pool.Exec(context.Background(), `UPDATE applications SET run_mode = 'job' WHERE id = $1`, job)
	require.NoError(t, err)

	// A client-sent condition is not part of the contract at all.
	code, body := f.put(t, f.member, a, map[string]any{
		"dependencies": []any{map[string]any{"kind": "application", "target_id": job, "condition": "ready"}},
	})
	require.Equal(t, http.StatusBadRequest, code, "unknown field must not be silently ignored: %v", body)

	code, body = f.put(t, f.member, a, deps(appDep(job)))
	require.Equal(t, http.StatusOK, code, "%v", body)
	d := body["dependencies"].([]any)[0].(map[string]any)
	require.Equal(t, "completed", d["condition"])
	require.Equal(t, "job", d["target_run_mode"])
}

func TestDependencies_Refusals(t *testing.T) {
	f := newDepsFixture(t)
	a, b := f.app(t, "a"), f.app(t, "b")

	// Another project: the message must not say whether the target exists elsewhere.
	otherProject := extractID(env.CreateProject(t, f.member, "Other", "other")["id"])
	foreign := f.appIn(t, otherProject, f.member, "foreign")
	code, body := f.put(t, f.member, a, deps(appDep(foreign)))
	require.Equal(t, http.StatusBadRequest, code)
	msgForeign := fmt.Sprint(body["error"])
	missing := "00000000-0000-4000-8000-000000000000"
	code, body = f.put(t, f.member, a, deps(appDep(missing)))
	require.Equal(t, http.StatusBadRequest, code)
	require.Equal(t, msgForeign[:len("application ")], fmt.Sprint(body["error"])[:len("application ")])
	require.Contains(t, msgForeign, "was not found in this project")
	require.Contains(t, fmt.Sprint(body["error"]), "was not found in this project")
	foreignDB := seedDatabaseRow(t, otherProject, "elsewhere")
	code, body = f.put(t, f.member, a, deps(dbDep(foreignDB)))
	require.Equal(t, http.StatusBadRequest, code)
	require.Contains(t, fmt.Sprint(body["error"]), "was not found in this project")

	cases := []struct {
		name string
		body any
		want string
	}{
		{"itself", deps(appDep(a)), "itself"},
		{"duplicate", deps(appDep(b), appDep(b)), "duplicate"},
		{"timeout too small", map[string]any{"dependencies": []any{}, "timeout_seconds": 5}, "timeout_seconds"},
		{"timeout too large", map[string]any{"dependencies": []any{}, "timeout_seconds": 1801}, "timeout_seconds"},
		{"bad kind", deps(map[string]any{"kind": "volume", "target_id": b}), "kind"},
		{"bad id", deps(appDep("nope")), "invalid target_id"},
		{"missing list", map[string]any{"timeout_seconds": nil}, "invalid request body"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			code, body := f.put(t, f.member, a, tc.body)
			require.Equal(t, http.StatusBadRequest, code, "%v", body)
			require.Contains(t, fmt.Sprint(body["error"]), tc.want)
		})
	}

	// Nothing from the refused requests was saved.
	_, got := f.get(t, f.member, a)
	require.Empty(t, got["dependencies"])
}

func TestDependencies_MoreThanTwentyRefused(t *testing.T) {
	f := newDepsFixture(t)
	a := f.app(t, "a")
	var items []map[string]any
	for i := 0; i < 21; i++ {
		items = append(items, appDep(f.app(t, fmt.Sprintf("t%d", i))))
	}
	code, body := f.put(t, f.member, a, deps(items...))
	require.Equal(t, http.StatusBadRequest, code)
	require.Contains(t, fmt.Sprint(body["error"]), "20")
	code, _ = f.put(t, f.member, a, deps(items[:20]...))
	require.Equal(t, http.StatusOK, code, "20 is allowed")
}

func TestDependencies_CyclesAreRefusedAndNamed(t *testing.T) {
	f := newDepsFixture(t)
	a, b, c := f.app(t, "api"), f.app(t, "worker"), f.app(t, "cron")

	code, _ := f.put(t, f.member, a, deps(appDep(b)))
	require.Equal(t, http.StatusOK, code)
	code, body := f.put(t, f.member, b, deps(appDep(a)))
	require.Equal(t, http.StatusBadRequest, code)
	require.Contains(t, fmt.Sprint(body["error"]), "worker → api → worker")

	// Through an existing edge the request does not touch: a→b (stored), b→c (stored),
	// then c→a would close it.
	code, _ = f.put(t, f.member, b, deps(appDep(c)))
	require.Equal(t, http.StatusOK, code)
	code, body = f.put(t, f.member, c, deps(appDep(a)))
	require.Equal(t, http.StatusBadRequest, code)
	require.Contains(t, fmt.Sprint(body["error"]), "cycle")
	require.Contains(t, fmt.Sprint(body["error"]), "cron → api → worker → cron")

	// A replace that drops the edge which would close the loop is fine.
	code, _ = f.put(t, f.member, a, deps())
	require.Equal(t, http.StatusOK, code)
	code, _ = f.put(t, f.member, c, deps(appDep(a)))
	require.Equal(t, http.StatusOK, code)
}

func TestDependencies_PreviewsAreRefusedBothWays(t *testing.T) {
	f := newDepsFixture(t)
	parent, other := f.app(t, "parent"), f.app(t, "other")
	preview := f.app(t, "preview")
	_, err := env.Pool.Exec(context.Background(), `UPDATE applications SET parent_application_id = $1, branch = 'feat/x' WHERE id = $2`, parent, preview)
	require.NoError(t, err)

	code, body := f.put(t, f.member, preview, deps(appDep(other)))
	require.Equal(t, http.StatusBadRequest, code)
	require.Contains(t, fmt.Sprint(body["error"]), "preview")
	code, body = f.put(t, f.member, other, deps(appDep(preview)))
	require.Equal(t, http.StatusBadRequest, code)
	require.Contains(t, fmt.Sprint(body["error"]), "preview")
}

func TestDependencies_DeletingTheTargetRemovesTheEdge(t *testing.T) {
	f := newDepsFixture(t)
	a, b := f.app(t, "a"), f.app(t, "b")
	dbID := seedDatabaseRow(t, f.projectID, "pg")
	code, _ := f.put(t, f.member, a, deps(appDep(b), dbDep(dbID)))
	require.Equal(t, http.StatusOK, code)

	// The database delete dialog names who depends on it.
	resp := env.DoRequest(t, "GET", fmt.Sprintf("/api/projects/%s/databases/%s/deletion-impact", f.projectID, dbID), nil, testutil.AuthHeader(f.member))
	require.Equal(t, http.StatusOK, resp.StatusCode)
	impact := readJSONClose(t, resp)
	require.Len(t, impact["dependents"], 1)
	require.Equal(t, "a", impact["dependents"].([]any)[0].(map[string]any)["name"])

	_, err := env.Pool.Exec(context.Background(), `DELETE FROM databases WHERE id = $1`, dbID)
	require.NoError(t, err)
	_, err = env.Pool.Exec(context.Background(), `DELETE FROM applications WHERE id = $1`, b)
	require.NoError(t, err)
	var n int
	require.NoError(t, env.Pool.QueryRow(context.Background(), `SELECT count(*) FROM application_dependencies`).Scan(&n))
	require.Zero(t, n)
}

func TestDependencies_UpdateIsAudited(t *testing.T) {
	resetDB(t)
	auditSvc := service.NewAuditService(env.Queries)
	auditCtx, cancelAudit := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { auditSvc.Run(auditCtx); close(done) }()
	t.Cleanup(func() { cancelAudit(); <-done })
	env := testutil.SetupTestServer(env.Pool, env.Queries, auditSvc)
	t.Cleanup(func() { env.Server.Close(); _ = env.Redis.Close(); env.RedisSrv.Close() })
	admin := env.SetupAdmin(t, "deps-audit@test.com", "password123")
	pid := extractID(env.CreateProject(t, admin, "Deps", "deps")["id"])
	mk := func(name string) string {
		a := env.CreateApplication(t, admin, pid, map[string]any{"name": name, "type": "image", "build_type": "image", "source_image": "busybox:latest"})
		return extractID(a["id"])
	}
	a, b := mk("web"), mk("migrate")

	resp := env.DoRequest(t, "PUT", fmt.Sprintf("/api/projects/%s/applications/%s/dependencies", pid, a),
		deps(appDep(b)), testutil.AuthHeader(admin))
	require.Equal(t, http.StatusOK, resp.StatusCode)
	_ = resp.Body.Close()

	require.Eventually(t, func() bool {
		var n int
		err := env.Pool.QueryRow(context.Background(),
			`SELECT count(*) FROM audit_logs WHERE action='application.dependencies.update' AND details->'dependencies'->0->>'name'='migrate'`).Scan(&n)
		return err == nil && n == 1
	}, 2*time.Second, 20*time.Millisecond)
}

// Templates are the first real user of the wait: instantiating one writes a row per
// depends_on entry, so each app's first deploy waits for its database to be ready
// instead of racing it.
func TestDependencies_InstantiatingATemplateWritesRealRows(t *testing.T) {
	resetDB(t)
	env.Asynq.Tasks = nil
	t.Cleanup(func() { env.Asynq.Tasks = nil })
	admin := env.SetupAdmin(t, "deps-tpl@test.com", "password123")

	// metabase: one service with depends_on: ["appdb"], one postgres database.
	resp := env.DoRequest(t, "POST", "/api/templates/metabase/instantiate", map[string]any{"new_project_name": "BI"}, testutil.AuthHeader(admin))
	require.Equal(t, http.StatusAccepted, resp.StatusCode)
	_ = readJSONClose(t, resp)

	var kind, condition, appName, dbName string
	require.NoError(t, env.Pool.QueryRow(context.Background(), `
		SELECT CASE WHEN d.depends_on_database_id IS NOT NULL THEN 'database' ELSE 'application' END,
		       d.condition, a.name, COALESCE(db.name, '')
		FROM application_dependencies d
		JOIN applications a ON a.id = d.application_id
		LEFT JOIN databases db ON db.id = d.depends_on_database_id`).Scan(&kind, &condition, &appName, &dbName))
	require.Equal(t, "database", kind)
	require.Equal(t, "ready", condition)
	require.Equal(t, "metabase", appName)
	require.Equal(t, "appdb", dbName)
	var n int
	require.NoError(t, env.Pool.QueryRow(context.Background(), `SELECT count(*) FROM application_dependencies`).Scan(&n))
	require.Equal(t, 1, n)
}
