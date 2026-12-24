package worker_test

import (
	"bytes"
	"context"
	"testing"
	"time"

	"github.com/docker/docker/pkg/stdcopy"
	"github.com/hibiken/asynq"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/belune-hq/belune/internal/status"
	"github.com/belune-hq/belune/internal/store/generated"
	"github.com/belune-hq/belune/internal/testutil"
)

func makeJob(t *testing.T, id pgtype.UUID, timeoutSeconds int) {
	t.Helper()
	_, err := testPool.Exec(context.Background(),
		`UPDATE applications SET run_mode = 'job', job_timeout_seconds = NULLIF($2, 0) WHERE id = $1`, id, int32(timeoutSeconds))
	require.NoError(t, err)
}

func runJobDeploy(t *testing.T, rt *testutil.MockContainerRuntime, appID, depID pgtype.UUID) error {
	t.Helper()
	return depHandler(rt).HandleDeployTask(context.Background(), asynq.NewTask("deploy", mustMarshalPayload(t, appID, depID)))
}

func TestJob_ExitZeroIsSuccessAndTheAppIsStopped(t *testing.T) {
	t.Cleanup(func() { _ = testutil.TruncateAll(context.Background(), testPool) })
	app, dep := seedApp(t)
	makeJob(t, app.ID, 0)
	rt := &testutil.MockContainerRuntime{WaitFunc: func(context.Context, string) (int, error) { return 0, nil }}

	require.NoError(t, runJobDeploy(t, rt, app.ID, dep.ID))

	require.Len(t, rt.CreateCalls, 1)
	assert.Equal(t, "no", rt.CreateCalls[0].RestartPolicy, "⛔ a job must never be restarted by Docker")
	assert.False(t, rt.CreateCalls[0].AutoRemove, "the finished container must stay, with its logs")
	assert.Len(t, rt.WaitCalls, 1)
	got, _ := testQueries.GetDeployment(context.Background(), dep.ID)
	assert.Equal(t, status.DeploymentSuccess, got.Status)
	a, _ := testQueries.GetApplication(context.Background(), app.ID)
	assert.Equal(t, status.ApplicationStopped, a.Status)
	assert.Contains(t, deployLogOf(t, dep.ID), "Job finished: exit code 0")
	// Only the PREVIOUS run's container is removed (before the new one), never the new one.
	assert.NotContains(t, rt.RemoveCalls, "mock-container-id")
}

func TestJob_NonZeroExitFailsWithTheCodeAndErrorsTheApp(t *testing.T) {
	t.Cleanup(func() { _ = testutil.TruncateAll(context.Background(), testPool) })
	app, dep := seedApp(t)
	makeJob(t, app.ID, 0)
	rt := &testutil.MockContainerRuntime{WaitFunc: func(context.Context, string) (int, error) { return 3, nil }}

	require.Error(t, runJobDeploy(t, rt, app.ID, dep.ID))

	got, _ := testQueries.GetDeployment(context.Background(), dep.ID)
	assert.Equal(t, status.DeploymentFailed, got.Status)
	assert.Equal(t, "exited with code 3", got.ErrorMessage.String)
	a, _ := testQueries.GetApplication(context.Background(), app.ID)
	assert.Equal(t, status.ApplicationError, a.Status)
	assert.NotContains(t, rt.RemoveCalls, "mock-container-id", "a failed run's container is the evidence: it is kept")
}

func TestJob_TimeoutStopsTheContainerAndFails(t *testing.T) {
	t.Cleanup(func() { _ = testutil.TruncateAll(context.Background(), testPool) })
	app, dep := seedApp(t)
	makeJob(t, app.ID, 1)
	rt := &testutil.MockContainerRuntime{WaitFunc: func(ctx context.Context, _ string) (int, error) {
		<-ctx.Done() // a job that never finishes
		return -1, ctx.Err()
	}}

	start := time.Now()
	require.Error(t, runJobDeploy(t, rt, app.ID, dep.ID))
	assert.Less(t, time.Since(start), 10*time.Second)

	assert.Contains(t, rt.StopCalls, "mock-container-id", "the timed-out job is stopped")
	got, _ := testQueries.GetDeployment(context.Background(), dep.ID)
	assert.Equal(t, status.DeploymentFailed, got.Status)
	assert.Equal(t, "timed out after 1s", got.ErrorMessage.String)
}

func TestJob_ServiceDeployStillUsesTheUnlessStoppedDefault(t *testing.T) {
	t.Cleanup(func() { _ = testutil.TruncateAll(context.Background(), testPool) })
	app, dep := seedApp(t)
	rt := &testutil.MockContainerRuntime{}
	require.NoError(t, runJobDeploy(t, rt, app.ID, dep.ID))
	require.Len(t, rt.CreateCalls, 1)
	assert.Empty(t, rt.CreateCalls[0].RestartPolicy)
	assert.Empty(t, rt.WaitCalls, "a service is never waited on")
}

// A dependent of a job waits for the job's run to finish, then for its success.
func TestJob_DependentWaitsForTheJobAndStartsOnSuccess(t *testing.T) {
	t.Cleanup(func() { _ = testutil.TruncateAll(context.Background(), testPool) })
	app, dep := seedApp(t)
	job := seedSibling(t, app, "migrate", status.ApplicationStopped)
	makeJob(t, job.ID, 0)
	jobDep := seedDeployment(t, job.ID, status.DeploymentDeploying)
	dependOnApp(t, app, job, "completed")

	go func() {
		time.Sleep(150 * time.Millisecond)
		_, _ = testQueries.UpdateDeploymentStatus(context.Background(), generated.UpdateDeploymentStatusParams{ID: jobDep.ID, Status: status.DeploymentSuccess})
	}()
	rt := &testutil.MockContainerRuntime{}
	require.NoError(t, runJobDeploy(t, rt, app.ID, dep.ID))
	logs := deployLogOf(t, dep.ID)
	assert.Contains(t, logs, "Waiting for migrate (running)")
	assert.Contains(t, logs, "migrate is ready")
}

// The job's output reaches the deploy log once-stamped. Docker prefixes every line
// with its own RFC3339Nano time when asked for timestamps, and the deploy log stamps
// each line itself, so without the stripper every line read
// "2026-12-17T18:16:54.711Z migrating" under its own time (found in the v0.3.13-rc1
// drill). And a job's log does not describe it as "web ×1".
func TestJob_OutputReachesTheDeployLogWithoutDockersTimestamps(t *testing.T) {
	t.Cleanup(func() { _ = testutil.TruncateAll(context.Background(), testPool) })
	app, dep := seedApp(t)
	makeJob(t, app.ID, 0)

	var body bytes.Buffer
	_, _ = stdcopy.NewStdWriter(&body, stdcopy.Stdout).Write([]byte(
		"2026-12-17T18:16:54.711300601Z migrating\n2026-12-17T18:17:14.717011111Z done\n"))
	_, _ = stdcopy.NewStdWriter(&body, stdcopy.Stderr).Write([]byte(
		"2026-12-17T18:17:14.800000000Z warning: no rows"))
	rt := &testutil.MockContainerRuntime{
		WaitFunc:           func(context.Context, string) (int, error) { return 0, nil },
		ContainerLogsBody_: map[string]string{"mock-container-id": body.String()},
	}

	require.NoError(t, runJobDeploy(t, rt, app.ID, dep.ID))

	log := deployLogOf(t, dep.ID)
	assert.Contains(t, log, `"msg":"migrating"`)
	assert.Contains(t, log, `"msg":"done"`)
	assert.Contains(t, log, `"msg":"warning: no rows"`, "a last line without a newline is still flushed")
	assert.NotContains(t, log, "2026-12-17T18:16:54.711300601Z")
	assert.Contains(t, log, `"msg":"Image ready"`)
	assert.NotContains(t, log, "deploying web")
}
