package worker_test

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hibiken/asynq"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/belune-hq/belune/internal/instances"
	"github.com/belune-hq/belune/internal/runtime"
	"github.com/belune-hq/belune/internal/status"
	"github.com/belune-hq/belune/internal/store/generated"
	"github.com/belune-hq/belune/internal/testutil"
	"github.com/belune-hq/belune/internal/worker"
)

// shared seeds a parent ("vpn", running and successfully deployed) and a child set
// to run inside it, and returns both with the child's pending deployment.
func shared(t *testing.T) (parent, child generated.Application, childDep generated.Deployment) {
	t.Helper()
	ctx := context.Background()
	require.NoError(t, testutil.TruncateAll(ctx, testPool))
	t.Cleanup(func() { _ = testutil.TruncateAll(ctx, testPool) })
	child, childDep = seedApp(t)
	parent = seedSibling(t, child, "vpn", status.ApplicationRunning)
	seedDeployment(t, parent.ID, status.DeploymentSuccess)
	require.NoError(t, testQueries.SetApplicationNetworkParent(ctx, generated.SetApplicationNetworkParentParams{
		ID: child.ID, NetworkParentID: parent.ID,
	}))
	return parent, reload(t, child.ID), childDep
}

func reload(t *testing.T, id pgtype.UUID) generated.Application {
	t.Helper()
	a, err := testQueries.GetApplication(context.Background(), id)
	require.NoError(t, err)
	return a
}

// succeeded marks a deployment successful with an image, which is what a later
// recreate runs from.
func succeeded(t *testing.T, d generated.Deployment) {
	t.Helper()
	require.NoError(t, testQueries.UpdateDeploymentImageTag(context.Background(), generated.UpdateDeploymentImageTagParams{
		ID: d.ID, ImageTag: pgtype.Text{String: "nginx:alpine", Valid: true},
	}))
	_, err := testQueries.UpdateDeploymentStatus(context.Background(), generated.UpdateDeploymentStatusParams{ID: d.ID, Status: status.DeploymentSuccess})
	require.NoError(t, err)
}

// attach marks the child as actually running inside the parent, as a deploy does.
func attach(t *testing.T, child, parent generated.Application) generated.Application {
	t.Helper()
	require.NoError(t, testQueries.SetApplicationNetworkJoined(context.Background(), generated.SetApplicationNetworkJoinedParams{
		ID: child.ID, NetworkJoinedID: parent.ID,
	}))
	return reload(t, child.ID)
}

func running(at time.Time) *runtime.ContainerState {
	return &runtime.ContainerState{Status: "running", StartedAt: at}
}

func TestChildIsCreatedInsideTheParentsNetwork(t *testing.T) {
	ctx := context.Background()
	parent, child, dep := shared(t)
	// The name is the parent's instance ROW, never minted from its slug.
	_, err := testPool.Exec(ctx, `UPDATE application_instances SET container_name = 'vpn-row-name' WHERE application_id = $1`, parent.ID)
	require.NoError(t, err)
	_, err = testQueries.CreateDomain(ctx, generated.CreateDomainParams{
		ApplicationID: child.ID, Hostname: "torrent.test", Path: "/", SslMode: "off",
		ContainerPort: pgtype.Int4{Int32: 8081, Valid: true},
	})
	require.NoError(t, err)

	rt := &testutil.MockContainerRuntime{InspectStates: map[string]*runtime.ContainerState{"vpn-row-name": running(time.Now())}}
	pm := &testutil.MockProxyManager{}
	require.NoError(t, deploy(t, child, dep, rt, pm))

	require.Len(t, rt.CreateCalls, 1)
	c := rt.CreateCalls[0]
	assert.Equal(t, "vpn-row-name", c.JoinNetworkOf)
	assert.Empty(t, c.Network)
	assert.Empty(t, c.NetworkAliases)
	assert.Empty(t, c.Ports)
	assert.Empty(t, c.PortBindings)
	assert.Equal(t, parent.ID, reload(t, child.ID).NetworkJoinedID, "what it was created in is recorded")

	require.NotEmpty(t, pm.AddedRoutes)
	assert.Equal(t, []string{"http://vpn-row-name:8081"}, pm.AddedRoutes[0].Upstreams, "parent's name, child's port")
	names, err := instances.RoutableContainerNames(ctx, testQueries, child.ID)
	require.NoError(t, err)
	assert.Equal(t, []string{"vpn-row-name"}, names, "the reconciler and domain handlers resolve the same way")
	own, err := instances.OwnRoutableContainerNames(ctx, testQueries, child.ID)
	require.NoError(t, err)
	assert.Equal(t, []string{child.Slug}, own)
}

// Saving the setting does nothing until the child deploys, routing included.
func TestASavedParentDoesNotMoveTheRouteBeforeADeploy(t *testing.T) {
	_, child, _ := shared(t)
	names, err := instances.RoutableContainerNames(context.Background(), testQueries, child.ID)
	require.NoError(t, err)
	assert.Equal(t, []string{child.Slug}, names)
}

// The route and the health probe come from one resolution and cannot disagree.
func TestChildRouteAndProbeUseTheSameUpstream(t *testing.T) {
	ctx := context.Background()
	parent, child, dep := shared(t)
	var probed atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { probed.Add(1) }))
	t.Cleanup(srv.Close)
	host, port, err := net.SplitHostPort(strings.TrimPrefix(srv.URL, "http://"))
	require.NoError(t, err)
	portN, err := strconv.Atoi(port)
	require.NoError(t, err)
	_, err = testPool.Exec(ctx, `UPDATE application_instances SET container_name = $2 WHERE application_id = $1`, parent.ID, host)
	require.NoError(t, err)
	_, err = testPool.Exec(ctx, `UPDATE applications SET health_check_type = 'http', health_check_path = '/up', health_check_timeout_seconds = 5, container_port = $2 WHERE id = $1`, child.ID, portN)
	require.NoError(t, err)
	_, err = testQueries.CreateDomain(ctx, generated.CreateDomainParams{ApplicationID: child.ID, Hostname: "torrent.test", Path: "/", SslMode: "off"})
	require.NoError(t, err)

	rt := &testutil.MockContainerRuntime{InspectStates: map[string]*runtime.ContainerState{host: running(time.Now())}}
	pm := &testutil.MockProxyManager{}
	require.NoError(t, deploy(t, child, dep, rt, pm))
	require.NotEmpty(t, pm.AddedRoutes)
	assert.Equal(t, []string{srv.URL}, pm.AddedRoutes[0].Upstreams)
	assert.Positive(t, probed.Load(), "the probe reached the same address")
}

func TestChildWaitsForItsParent(t *testing.T) {
	t.Run("waits while the parent deploys", func(t *testing.T) {
		parent, child, dep := shared(t)
		inflight := seedDeployment(t, parent.ID, status.DeploymentDeploying)
		rt := &testutil.MockContainerRuntime{InspectStates: map[string]*runtime.ContainerState{parent.Slug: running(time.Now())}}
		go func() {
			time.Sleep(150 * time.Millisecond)
			_, _ = testQueries.UpdateDeploymentStatus(context.Background(), generated.UpdateDeploymentStatusParams{ID: inflight.ID, Status: status.DeploymentSuccess})
		}()
		start := time.Now()
		require.NoError(t, depHandler(rt).HandleDeployTask(context.Background(), asynq.NewTask("deploy", mustMarshalPayload(t, child.ID, dep.ID))))
		assert.GreaterOrEqual(t, time.Since(start), 140*time.Millisecond)
		assert.Contains(t, deployLogOf(t, dep.ID), "Waiting for vpn (deploying)")
	})
	t.Run("fails at once when the parent is stopped", func(t *testing.T) {
		parent, child, dep := shared(t)
		setStatus(t, parent.ID, status.ApplicationStopped)
		rt := &testutil.MockContainerRuntime{}
		err := depHandler(rt).HandleDeployTask(context.Background(), asynq.NewTask("deploy", mustMarshalPayload(t, child.ID, dep.ID)))
		require.ErrorContains(t, err, `dependency "vpn": is stopped`)
		assertUntouched(t, rt)
	})
	// A parent's deploy that failed only because a child did not come back must not
	// then refuse that child's fix.
	t.Run("a serving parent with a failed last deploy is still joinable", func(t *testing.T) {
		parent, child, dep := shared(t)
		seedDeployment(t, parent.ID, status.DeploymentFailed)
		rt := &testutil.MockContainerRuntime{InspectStates: map[string]*runtime.ContainerState{parent.Slug: running(time.Now())}}
		require.NoError(t, depHandler(rt).HandleDeployTask(context.Background(), asynq.NewTask("deploy", mustMarshalPayload(t, child.ID, dep.ID))))
		require.Len(t, rt.CreateCalls, 1)
	})
}

// unhealthyParent is a parent that deployed fine and whose health check now fails,
// which is a VPN client with its tunnel down.
func unhealthyParent(t *testing.T) (parent, child generated.Application, dep generated.Deployment, rt *testutil.MockContainerRuntime) {
	t.Helper()
	parent, child, dep = shared(t)
	setStatus(t, parent.ID, status.ApplicationUnhealthy)
	state := running(time.Now())
	state.Health = "unhealthy"
	rt = &testutil.MockContainerRuntime{InspectStates: map[string]*runtime.ContainerState{parent.Slug: state}}
	return parent, child, dep, rt
}

// The child only needs the parent's network, which exists while its container runs.
func TestChildDoesNotWaitForItsParentsHealth(t *testing.T) {
	_, child, dep, rt := unhealthyParent(t)
	setDepTimeout(t, child.ID, 2*time.Second)
	start := time.Now()
	require.NoError(t, depHandler(rt).HandleDeployTask(context.Background(), asynq.NewTask("deploy", mustMarshalPayload(t, child.ID, dep.ID))))
	assert.Less(t, time.Since(start), 2*time.Second)
	require.Len(t, rt.CreateCalls, 1)
	assert.Equal(t, child.Slug, rt.CreateCalls[0].Name)
}

// A stored edge to the parent is the user asking for healthy, and still gets it.
func TestAStoredEdgeOnTheParentStillWaitsForHealthy(t *testing.T) {
	parent, child, dep, rt := unhealthyParent(t)
	dependOnApp(t, child, parent, "ready")
	setDepTimeout(t, child.ID, time.Second)
	err := depHandler(rt).HandleDeployTask(context.Background(), asynq.NewTask("deploy", mustMarshalPayload(t, child.ID, dep.ID)))
	require.ErrorContains(t, err, `dependency "vpn": not ready after 1s: unhealthy`)
	assertUntouched(t, rt)
}

// parentDeploy runs the parent's deploy with one attached, successfully deployed
// child, whose container state is childState.
func parentDeploy(t *testing.T, childState *runtime.ContainerState, prepare func(child generated.Application)) (*testutil.MockTaskEnqueuer, generated.Deployment, generated.Application, error) {
	t.Helper()
	parent, child, childDep := shared(t)
	succeeded(t, childDep)
	child = attach(t, child, parent)
	if prepare != nil {
		prepare(child)
	}
	dep := seedDeployment(t, parent.ID, status.DeploymentPending)

	states := map[string]*runtime.ContainerState{parent.Slug: running(time.Now())}
	if childState != nil {
		states[child.Slug] = childState
	}
	rt := &testutil.MockContainerRuntime{InspectStates: states}
	enq := &testutil.MockTaskEnqueuer{}
	h := depHandler(rt)
	h.Enqueuer = enq
	h.ReattachTimeout = 200 * time.Millisecond
	err := h.HandleDeployTask(context.Background(), asynq.NewTask("deploy", mustMarshalPayload(t, parent.ID, dep.ID)))
	require.Len(t, rt.CreateCalls, 1)
	assert.Equal(t, parent.Slug, rt.CreateCalls[0].Name, "a parent never rolls: two generations would share one port space")
	d, derr := testQueries.GetDeployment(context.Background(), dep.ID)
	require.NoError(t, derr)
	return enq, d, reload(t, parent.ID), err
}

func reattachPayloads(t *testing.T, enq *testutil.MockTaskEnqueuer) []worker.ReloadInstancePayload {
	t.Helper()
	var out []worker.ReloadInstancePayload
	for _, task := range enq.Tasks {
		if task.TypeName != worker.TypeReloadInstance {
			continue
		}
		var p worker.ReloadInstancePayload
		require.NoError(t, json.Unmarshal(task.Payload, &p))
		out = append(out, p)
	}
	return out
}

func TestParentDeployReattachesItsChildren(t *testing.T) {
	enq, dep, parent, err := parentDeploy(t, running(time.Now().Add(time.Hour)), nil)
	require.NoError(t, err)
	got := reattachPayloads(t, enq)
	require.Len(t, got, 1)
	assert.True(t, got[0].Reattach)
	assert.Equal(t, status.DeploymentSuccess, dep.Status)
	assert.Equal(t, status.ApplicationRunning, parent.Status)
	assert.Contains(t, dep.BuildLogs.String, "Reattaching Test App to vpn's new network")
}

func TestParentDeploySkipsAChildThatIsBeingDeployed(t *testing.T) {
	enq, dep, _, err := parentDeploy(t, nil, func(child generated.Application) {
		seedDeployment(t, child.ID, status.DeploymentBuilding)
	})
	require.NoError(t, err)
	assert.Empty(t, reattachPayloads(t, enq))
	assert.Contains(t, dep.BuildLogs.String, "Not reattaching Test App: it is being deployed")
}

func TestParentDeployFailsWhenAChildDoesNotComeBack(t *testing.T) {
	for name, state := range map[string]*runtime.ContainerState{
		"never running":                 {Status: "exited"},
		"still in the OLD namespace":    running(time.Now().Add(-time.Hour)),
		"running but restarting itself": {Status: "running", RestartCount: 2, StartedAt: time.Now().Add(time.Hour)},
	} {
		t.Run(name, func(t *testing.T) {
			_, dep, parent, err := parentDeploy(t, state, nil)
			require.ErrorContains(t, err, `network child "Test App" did not come back`)
			require.True(t, errors.Is(err, asynq.SkipRetry))
			assert.Equal(t, status.DeploymentFailed, dep.Status)
			assert.Contains(t, dep.ErrorMessage.String, "Test App")
			assert.Equal(t, status.ApplicationRunning, parent.Status, "the parent itself is up and is not rolled back")
		})
	}
}

func TestNeitherEndOfASharedNetworkRolls(t *testing.T) {
	parent, child, dep := shared(t)
	rt := &testutil.MockContainerRuntime{InspectStates: map[string]*runtime.ContainerState{parent.Slug: running(time.Now())}}
	require.NoError(t, deploy(t, child, dep, rt, &testutil.MockProxyManager{}))
	require.Len(t, rt.CreateCalls, 1)
	assert.Equal(t, child.Slug, rt.CreateCalls[0].Name, "a child recreates in place")
	// The parent is covered in parentDeploy; a child still inside but cleared, here.
	require.NoError(t, testQueries.SetApplicationNetworkParent(context.Background(), generated.SetApplicationNetworkParentParams{ID: child.ID}))
	dep2 := seedDeployment(t, child.ID, status.DeploymentPending)
	rt = &testutil.MockContainerRuntime{}
	require.NoError(t, deploy(t, reload(t, child.ID), dep2, rt, &testutil.MockProxyManager{}))
	assert.Equal(t, child.Slug, rt.CreateCalls[0].Name)
	assert.Empty(t, rt.CreateCalls[0].JoinNetworkOf)
	assert.False(t, reload(t, child.ID).NetworkJoinedID.Valid)
}

func TestReattachTask(t *testing.T) {
	run := func(t *testing.T, parentState *runtime.ContainerState) *testutil.MockContainerRuntime {
		parent, child, childDep := shared(t)
		succeeded(t, childDep)
		child = attach(t, child, parent)
		rows, err := testQueries.ListRoutableInstancesByApplication(context.Background(), child.ID)
		require.NoError(t, err)
		rt := &testutil.MockContainerRuntime{InspectStates: map[string]*runtime.ContainerState{}}
		if parentState != nil {
			rt.InspectStates[parent.Slug] = parentState
		}
		task, _, err := worker.NewReattachTask(child.ID, rows[0].ID)
		require.NoError(t, err)
		require.NoError(t, newTestHandler(rt, &testutil.MockProxyManager{}).HandleReloadInstanceTask(context.Background(), task),
			"a reattach never fails: an archived task would hold its id")
		return rt
	}
	t.Run("recreates the child inside the parent", func(t *testing.T) {
		rt := run(t, running(time.Now()))
		require.Len(t, rt.CreateCalls, 1)
		assert.NotEmpty(t, rt.CreateCalls[0].JoinNetworkOf)
	})
	t.Run("leaves the container alone while the parent is down", func(t *testing.T) {
		rt := run(t, &runtime.ContainerState{Status: "exited"})
		assert.Empty(t, rt.RemoveCalls)
		assert.Empty(t, rt.CreateCalls)
	})
}
