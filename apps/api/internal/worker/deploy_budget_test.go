package worker_test

import (
	"context"
	"testing"
	"time"

	"github.com/hibiken/asynq"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/belune-hq/belune/internal/runtime"
	"github.com/belune-hq/belune/internal/status"
	"github.com/belune-hq/belune/internal/testutil"
)

// The deploy task runs under asynq.Timeout (45 min by default) and the wait and the job
// have their own, larger budgets. When the task's deadline wins, the deployment row must
// still end terminal: nothing sweeps a row left `deploying`, and every dependent would
// wait on it forever.

func deployWith(t *testing.T, ctx context.Context, rt *testutil.MockContainerRuntime, appID, depID pgtype.UUID) error {
	t.Helper()
	return depHandler(rt).HandleDeployTask(ctx, asynq.NewTask("deploy", mustMarshalPayload(t, appID, depID)))
}

func neverFinishes(ctx context.Context, _ string) (int, error) {
	<-ctx.Done()
	return -1, ctx.Err()
}

// T1: a 40-minute job inside a task with 200ms left. The reserve (3 min by default) is
// bigger than what remains, so the job gets no time at all: it must fail at once, say
// why in the log, and stop the container.
func TestBudget_JobIsClampedToTheTaskDeadline(t *testing.T) {
	t.Cleanup(func() { _ = testutil.TruncateAll(context.Background(), testPool) })
	app, dep := seedApp(t)
	makeJob(t, app.ID, 2400)
	rt := &testutil.MockContainerRuntime{WaitFunc: neverFinishes}

	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	require.Error(t, deployWith(t, ctx, rt, app.ID, dep.ID))
	assert.Less(t, time.Since(start), 5*time.Second)

	got, _ := testQueries.GetDeployment(context.Background(), dep.ID)
	assert.Equal(t, status.DeploymentFailed, got.Status, "the row must not stay deploying")
	assert.Contains(t, got.ErrorMessage.String, "timed out after")
	assert.Contains(t, deployLogOf(t, dep.ID), "limited to 0s so the deploy finishes within its task time limit")
	assert.Contains(t, rt.StopCalls, "mock-container-id")
}

// T1b: the task ends (cancelled) while the job runs. The failure writes must survive
// the cancelled context, and the container must not be left running unowned.
func TestBudget_JobIsStoppedAndFailedWhenTheTaskIsCancelled(t *testing.T) {
	t.Cleanup(func() { _ = testutil.TruncateAll(context.Background(), testPool) })
	app, dep := seedApp(t)
	makeJob(t, app.ID, 2400)
	rt := &testutil.MockContainerRuntime{WaitFunc: neverFinishes}

	ctx, cancel := context.WithCancel(context.Background())
	go func() { time.Sleep(200 * time.Millisecond); cancel() }()
	require.Error(t, deployWith(t, ctx, rt, app.ID, dep.ID))

	got, _ := testQueries.GetDeployment(context.Background(), dep.ID)
	assert.Equal(t, status.DeploymentFailed, got.Status, "⛔ the failure write must not ride the cancelled context")
	assert.Contains(t, got.ErrorMessage.String, "the deploy task was cancelled while the job was running")
	assert.Contains(t, rt.StopCalls, "mock-container-id", "a job must never be left running with no deployment to own it")
}

// T2: a dependency that never becomes ready, a 30-minute wait, 200ms of task left.
func TestBudget_WaitIsClampedToTheTaskDeadline(t *testing.T) {
	t.Cleanup(func() { _ = testutil.TruncateAll(context.Background(), testPool) })
	app, dep := seedApp(t)
	setStatus(t, app.ID, status.ApplicationRunning)
	target := seedSibling(t, app, "cache", status.ApplicationRunning)
	seedDeployment(t, target.ID, status.DeploymentSuccess)
	dependOnApp(t, app, target, "ready")
	setDepTimeout(t, app.ID, 30*time.Minute)
	rt := &testutil.MockContainerRuntime{InspectStates: map[string]*runtime.ContainerState{
		target.Slug: {Status: "running", Health: "starting"},
	}}

	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	require.Error(t, deployWith(t, ctx, rt, app.ID, dep.ID))

	got, _ := testQueries.GetDeployment(context.Background(), dep.ID)
	assert.Equal(t, status.DeploymentFailed, got.Status)
	assert.Contains(t, got.ErrorMessage.String, `dependency "cache": not ready after 0s`)
	assert.Contains(t, deployLogOf(t, dep.ID), "limited to 0s so the deploy finishes within its task time limit")
	assertUntouched(t, rt)
}

func TestBudget_WaitFailsTheRowWhenTheTaskIsCancelled(t *testing.T) {
	t.Cleanup(func() { _ = testutil.TruncateAll(context.Background(), testPool) })
	app, dep := seedApp(t)
	setStatus(t, app.ID, status.ApplicationRunning)
	target := seedSibling(t, app, "cache", status.ApplicationRunning)
	seedDeployment(t, target.ID, status.DeploymentSuccess)
	dependOnApp(t, app, target, "ready")
	setDepTimeout(t, app.ID, 30*time.Minute)
	rt := &testutil.MockContainerRuntime{InspectStates: map[string]*runtime.ContainerState{
		target.Slug: {Status: "running", Health: "starting"},
	}}

	ctx, cancel := context.WithCancel(context.Background())
	go func() { time.Sleep(200 * time.Millisecond); cancel() }()
	require.Error(t, deployWith(t, ctx, rt, app.ID, dep.ID))

	got, _ := testQueries.GetDeployment(context.Background(), dep.ID)
	assert.Equal(t, status.DeploymentFailed, got.Status, "⛔ the failure write must not ride the cancelled context")
	assert.Contains(t, got.ErrorMessage.String, "the deploy task was cancelled while waiting")
	assertUntouched(t, rt)
}

// With room to spare the configured value stands and nothing is logged about a limit.
func TestBudget_NoClampWithoutADeadline(t *testing.T) {
	t.Cleanup(func() { _ = testutil.TruncateAll(context.Background(), testPool) })
	app, dep := seedApp(t)
	makeJob(t, app.ID, 0)
	rt := &testutil.MockContainerRuntime{WaitFunc: func(context.Context, string) (int, error) { return 0, nil }}
	require.NoError(t, deployWith(t, context.Background(), rt, app.ID, dep.ID))
	assert.NotContains(t, deployLogOf(t, dep.ID), "task time limit")
}
