package worker_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/hibiken/asynq"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/belune-hq/belune/internal/runtime"
	"github.com/belune-hq/belune/internal/status"
	"github.com/belune-hq/belune/internal/store/generated"
	"github.com/belune-hq/belune/internal/testutil"
	"github.com/belune-hq/belune/internal/worker"
)

// seedSibling adds a second application to app's project, with the process type and
// instance row the worker resolves, and returns it. status is its applications.status.
func seedSibling(t *testing.T, app generated.Application, name, appStatus string) generated.Application {
	t.Helper()
	ctx := context.Background()
	sib, err := testQueries.CreateApplication(ctx, generated.CreateApplicationParams{
		ProjectID:              app.ProjectID,
		Name:                   name,
		Slug:                   app.Slug + "-" + name,
		Type:                   "image",
		SourceImage:            pgtype.Text{String: "nginx:alpine", Valid: true},
		BuildType:              "image",
		WebhookSecretEncrypted: []byte("ciphertext-" + name),
	})
	require.NoError(t, err)
	pt, err := testQueries.CreateProcessType(ctx, generated.CreateProcessTypeParams{
		ApplicationID: sib.ID, Name: "web", Replicas: 1, Routable: true,
	})
	require.NoError(t, err)
	_, err = testQueries.CreateInstance(ctx, generated.CreateInstanceParams{
		ApplicationID: sib.ID, ProcessTypeID: pt.ID, Idx: 1, ContainerName: sib.Slug, Status: "pending",
	})
	require.NoError(t, err)
	_, err = testQueries.UpdateApplicationStatus(ctx, generated.UpdateApplicationStatusParams{ID: sib.ID, Status: appStatus})
	require.NoError(t, err)
	return sib
}

func seedDeployment(t *testing.T, appID pgtype.UUID, st string) generated.Deployment {
	t.Helper()
	d, err := testQueries.CreateDeployment(context.Background(), generated.CreateDeploymentParams{
		ApplicationID: appID, Status: st, TriggeredBy: "manual",
	})
	require.NoError(t, err)
	return d
}

func dependOnApp(t *testing.T, dependent, target generated.Application, condition string) {
	t.Helper()
	_, err := testQueries.InsertApplicationDependency(context.Background(), generated.InsertApplicationDependencyParams{
		ApplicationID: dependent.ID, DependsOnApplicationID: target.ID, Condition: condition,
	})
	require.NoError(t, err)
}

func setStatus(t *testing.T, id pgtype.UUID, st string) {
	t.Helper()
	_, err := testQueries.UpdateApplicationStatus(context.Background(), generated.UpdateApplicationStatusParams{ID: id, Status: st})
	require.NoError(t, err)
}

func setDepTimeout(t *testing.T, id pgtype.UUID, d time.Duration) {
	t.Helper()
	// The API refuses under 10s; the column does not, and a test must not wait 10s.
	_, err := testPool.Exec(context.Background(), `UPDATE applications SET dependency_timeout_seconds = $2 WHERE id = $1`, id, int32(d/time.Second))
	require.NoError(t, err)
}

func depHandler(rt runtime.ContainerRuntime) *worker.TaskHandler {
	h := newTestHandler(rt, &testutil.MockProxyManager{})
	h.DependencyPollInterval = 5 * time.Millisecond
	return h
}

func deployLogOf(t *testing.T, depID pgtype.UUID) string {
	t.Helper()
	d, err := testQueries.GetDeployment(context.Background(), depID)
	require.NoError(t, err)
	return d.BuildLogs.String
}

// Nothing the failed wait did may touch the dependent's containers: nothing of the new
// deploy exists yet, and the old version must keep serving.
func assertUntouched(t *testing.T, rt *testutil.MockContainerRuntime) {
	t.Helper()
	assert.Empty(t, rt.StopCalls, "a failed wait must not stop anything")
	assert.Empty(t, rt.RemoveCalls, "a failed wait must not remove anything")
	assert.Empty(t, rt.CreateCalls, "a failed wait must not create anything")
}

func TestDependencies_DeployWaitsUntilTheDependencyDeploymentFinishes(t *testing.T) {
	t.Cleanup(func() { _ = testutil.TruncateAll(context.Background(), testPool) })
	app, dep := seedApp(t)
	target := seedSibling(t, app, "migrate", status.ApplicationRunning)
	targetDep := seedDeployment(t, target.ID, status.DeploymentDeploying) // in flight
	dependOnApp(t, app, target, "ready")

	rt := &testutil.MockContainerRuntime{InspectStates: map[string]*runtime.ContainerState{
		target.Slug: {Status: "running", Health: "healthy"},
	}}
	h := depHandler(rt)

	// The dependency's deploy finishes a moment after the dependent's starts. A reader
	// that only looked at the old success would have run ahead; this one must not.
	var created sync.WaitGroup
	created.Add(1)
	go func() {
		defer created.Done()
		time.Sleep(150 * time.Millisecond)
		_, _ = testQueries.UpdateDeploymentStatus(context.Background(), generated.UpdateDeploymentStatusParams{
			ID: targetDep.ID, Status: status.DeploymentSuccess,
		})
	}()

	start := time.Now()
	require.NoError(t, h.HandleDeployTask(context.Background(), asynq.NewTask("deploy", mustMarshalPayload(t, app.ID, dep.ID))))
	created.Wait()
	assert.GreaterOrEqual(t, time.Since(start), 140*time.Millisecond, "the deploy must have waited")
	assert.Len(t, rt.CreateCalls, 1, "and then deployed")

	logs := deployLogOf(t, dep.ID)
	assert.Contains(t, logs, "Waiting for migrate (deploying)")
	assert.Contains(t, logs, "migrate is ready")
	assert.Equal(t, 1, countOccurrences(logs, "Waiting for migrate"), "a reason is logged once, not once per poll")
}

func countOccurrences(s, sub string) int {
	n := 0
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			n++
		}
	}
	return n
}

func TestDependencies_PendingCountsAsInFlight(t *testing.T) {
	t.Cleanup(func() { _ = testutil.TruncateAll(context.Background(), testPool) })
	app, dep := seedApp(t)
	target := seedSibling(t, app, "api", status.ApplicationRunning)
	// An old success AND a new deployment created by the same webhook but not yet picked up.
	seedDeployment(t, target.ID, status.DeploymentSuccess)
	pending := seedDeployment(t, target.ID, status.DeploymentPending)
	dependOnApp(t, app, target, "ready")
	setDepTimeout(t, app.ID, time.Second)

	rt := &testutil.MockContainerRuntime{InspectStates: map[string]*runtime.ContainerState{target.Slug: {Status: "running"}}}
	err := depHandler(rt).HandleDeployTask(context.Background(), asynq.NewTask("deploy", mustMarshalPayload(t, app.ID, dep.ID)))
	require.Error(t, err)
	assert.Contains(t, err.Error(), `dependency "api": not ready after 1s: deploying`)
	assertUntouched(t, rt)
	_ = pending
}

func TestDependencies_FailedDependencyFailsTheDeployAndLeavesTheOldVersionServing(t *testing.T) {
	t.Cleanup(func() { _ = testutil.TruncateAll(context.Background(), testPool) })
	app, dep := seedApp(t)
	setStatus(t, app.ID, status.ApplicationRunning) // the old version is serving
	target := seedSibling(t, app, "migrate", status.ApplicationRunning)
	seedDeployment(t, target.ID, status.DeploymentFailed)
	dependOnApp(t, app, target, "ready")

	rt := &testutil.MockContainerRuntime{}
	err := depHandler(rt).HandleDeployTask(context.Background(), asynq.NewTask("deploy", mustMarshalPayload(t, app.ID, dep.ID)))
	require.Error(t, err)
	assertUntouched(t, rt)

	final, err := testQueries.GetDeployment(context.Background(), dep.ID)
	require.NoError(t, err)
	assert.Equal(t, status.DeploymentFailed, final.Status)
	assert.Equal(t, `dependency "migrate": its last deployment failed`, final.ErrorMessage.String)

	// The application is still flagged running: nothing was torn down.
	got, err := testQueries.GetApplication(context.Background(), app.ID)
	require.NoError(t, err)
	assert.Equal(t, status.ApplicationRunning, got.Status)
}

func TestDependencies_TimeoutNamesTheDependencyAndTheLastReason(t *testing.T) {
	t.Cleanup(func() { _ = testutil.TruncateAll(context.Background(), testPool) })
	app, dep := seedApp(t)
	setStatus(t, app.ID, status.ApplicationRunning)
	target := seedSibling(t, app, "cache", status.ApplicationRunning)
	seedDeployment(t, target.ID, status.DeploymentSuccess)
	dependOnApp(t, app, target, "ready")
	setDepTimeout(t, app.ID, time.Second)

	rt := &testutil.MockContainerRuntime{InspectStates: map[string]*runtime.ContainerState{
		target.Slug: {Status: "running", Health: "starting"},
	}}
	err := depHandler(rt).HandleDeployTask(context.Background(), asynq.NewTask("deploy", mustMarshalPayload(t, app.ID, dep.ID)))
	require.Error(t, err)
	assert.Contains(t, err.Error(), `dependency "cache": not ready after 1s: starting`)
	assertUntouched(t, rt)
	final, _ := testQueries.GetDeployment(context.Background(), dep.ID)
	assert.Equal(t, status.DeploymentFailed, final.Status)
	assert.Contains(t, final.ErrorMessage.String, "not ready after 1s: starting")
}

func TestDependencies_NoDependenciesMeansNoWait(t *testing.T) {
	t.Cleanup(func() { _ = testutil.TruncateAll(context.Background(), testPool) })
	app, dep := seedApp(t)
	rt := &testutil.MockContainerRuntime{}
	require.NoError(t, depHandler(rt).HandleDeployTask(context.Background(), asynq.NewTask("deploy", mustMarshalPayload(t, app.ID, dep.ID))))
	assert.NotContains(t, deployLogOf(t, dep.ID), "Waiting for")
}

func seedDepDatabase(t *testing.T, app generated.Application, dbStatus string) generated.Database {
	t.Helper()
	var id pgtype.UUID
	require.NoError(t, testPool.QueryRow(context.Background(), `
		INSERT INTO databases (project_id, type, name, slug, version, status, credentials_encrypted, internal_host, internal_port)
		VALUES ($1, 'postgres', 'pg', $2, '16', $3, '\x00', 'pg-host', 5432) RETURNING id`,
		app.ProjectID, app.Slug+"-pg", dbStatus).Scan(&id))
	db, err := testQueries.GetDatabase(context.Background(), id)
	require.NoError(t, err)
	return db
}

// ⛔⛔ A database whose status is "running" is not ready: the deploy must wait for the
// TCP probe, and a deploy against a database that never answers must time out.
func TestDependencies_DatabaseRunningIsNotReadiness(t *testing.T) {
	t.Cleanup(func() { _ = testutil.TruncateAll(context.Background(), testPool) })
	app, dep := seedApp(t)
	db := seedDepDatabase(t, app, status.DatabaseRunning)
	_, err := testQueries.InsertApplicationDependency(context.Background(), generated.InsertApplicationDependencyParams{
		ApplicationID: app.ID, DependsOnDatabaseID: db.ID, Condition: "ready",
	})
	require.NoError(t, err)
	setDepTimeout(t, app.ID, time.Second)

	rt := &testutil.MockContainerRuntime{}
	h := depHandler(rt)
	var probes []string
	var mu sync.Mutex
	h.ProbeTCP = func(_ context.Context, addr string) bool {
		mu.Lock()
		defer mu.Unlock()
		probes = append(probes, addr)
		return false
	}
	err = h.HandleDeployTask(context.Background(), asynq.NewTask("deploy", mustMarshalPayload(t, app.ID, dep.ID)))
	require.Error(t, err)
	assert.Contains(t, err.Error(), `dependency "pg": not ready after 1s: database is starting`)
	assertUntouched(t, rt)
	mu.Lock()
	assert.NotEmpty(t, probes)
	assert.Equal(t, "pg-host:5432", probes[0], "the probe dials the host and port the connection string uses")
	mu.Unlock()
}

func TestDependencies_DatabaseBecomesReadyWhenTheProbeAnswers(t *testing.T) {
	t.Cleanup(func() { _ = testutil.TruncateAll(context.Background(), testPool) })
	app, dep := seedApp(t)
	db := seedDepDatabase(t, app, status.DatabaseRunning)
	_, err := testQueries.InsertApplicationDependency(context.Background(), generated.InsertApplicationDependencyParams{
		ApplicationID: app.ID, DependsOnDatabaseID: db.ID, Condition: "ready",
	})
	require.NoError(t, err)

	rt := &testutil.MockContainerRuntime{}
	h := depHandler(rt)
	var calls int
	var mu sync.Mutex
	h.ProbeTCP = func(context.Context, string) bool {
		mu.Lock()
		defer mu.Unlock()
		calls++
		return calls >= 4 // not accepting connections through first-boot init
	}
	require.NoError(t, h.HandleDeployTask(context.Background(), asynq.NewTask("deploy", mustMarshalPayload(t, app.ID, dep.ID))))
	assert.Len(t, rt.CreateCalls, 1)
	logs := deployLogOf(t, dep.ID)
	assert.Contains(t, logs, "Waiting for pg (database is starting)")
	assert.Contains(t, logs, "pg is ready")
}

func TestDependencies_StoppedDatabaseFailsImmediately(t *testing.T) {
	t.Cleanup(func() { _ = testutil.TruncateAll(context.Background(), testPool) })
	app, dep := seedApp(t)
	db := seedDepDatabase(t, app, status.DatabaseStopped)
	_, err := testQueries.InsertApplicationDependency(context.Background(), generated.InsertApplicationDependencyParams{
		ApplicationID: app.ID, DependsOnDatabaseID: db.ID, Condition: "ready",
	})
	require.NoError(t, err)
	rt := &testutil.MockContainerRuntime{}
	start := time.Now()
	err = depHandler(rt).HandleDeployTask(context.Background(), asynq.NewTask("deploy", mustMarshalPayload(t, app.ID, dep.ID)))
	require.Error(t, err)
	assert.Contains(t, err.Error(), `dependency "pg": database is stopped`)
	assert.Less(t, time.Since(start), 2*time.Second, "a hopeless dependency must not wait out the timeout")
	assertUntouched(t, rt)
}
