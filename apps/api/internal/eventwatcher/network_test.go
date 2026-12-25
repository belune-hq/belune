package eventwatcher

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/belune-hq/belune/internal/runtime"
	"github.com/belune-hq/belune/internal/status"
	"github.com/belune-hq/belune/internal/store/generated"
	"github.com/belune-hq/belune/internal/testutil"
)

// networkChild adds a successfully deployed application running inside the
// fixture application's network.
func (f fixture) networkChild(t *testing.T) generated.Application {
	t.Helper()
	child, err := f.q.CreateApplication(f.ctx, generated.CreateApplicationParams{
		ProjectID: f.app.ProjectID, Name: "torrent", Slug: "p-torrent", Type: "image", BuildType: "image",
		SourceImage: pgtype.Text{String: "nginx", Valid: true},
	})
	require.NoError(t, err)
	pt, err := f.q.CreateProcessType(f.ctx, generated.CreateProcessTypeParams{ApplicationID: child.ID, Name: "web", Replicas: 1, Routable: true})
	require.NoError(t, err)
	_, err = f.q.CreateInstance(f.ctx, generated.CreateInstanceParams{
		ApplicationID: child.ID, ProcessTypeID: pt.ID, Idx: 1, ContainerName: child.Slug, Status: "running",
	})
	require.NoError(t, err)
	dep, err := f.q.CreateDeployment(f.ctx, generated.CreateDeploymentParams{ApplicationID: child.ID, Status: status.DeploymentPending, TriggeredBy: "manual"})
	require.NoError(t, err)
	require.NoError(t, f.q.UpdateDeploymentImageTag(f.ctx, generated.UpdateDeploymentImageTagParams{ID: dep.ID, ImageTag: pgtype.Text{String: "nginx", Valid: true}}))
	_, err = f.q.UpdateDeploymentStatus(f.ctx, generated.UpdateDeploymentStatusParams{ID: dep.ID, Status: status.DeploymentSuccess})
	require.NoError(t, err)
	require.NoError(t, f.q.SetApplicationNetworkParent(f.ctx, generated.SetApplicationNetworkParentParams{ID: child.ID, NetworkParentID: f.app.ID}))
	require.NoError(t, f.q.SetApplicationNetworkJoined(f.ctx, generated.SetApplicationNetworkJoinedParams{ID: child.ID, NetworkJoinedID: f.app.ID}))
	child, err = f.q.GetApplication(f.ctx, child.ID)
	require.NoError(t, err)
	return child
}

func (f fixture) routableEvent(app generated.Application, ev string) runtime.ContainerEvent {
	return runtime.ContainerEvent{ContainerName: app.Slug, Status: ev, Labels: map[string]string{
		labelApplicationID: pgUUIDToString(app.ID), runtime.LabelProcessType: "web", runtime.LabelInstanceIdx: "1",
	}}
}

func TestOnlyAParentsRoutableStartReattachesItsChildren(t *testing.T) {
	f := seed(t)
	f.runningApp(t)
	child := f.networkChild(t)
	worker := f.addWorker(t, status.ApplicationRunning)
	require.True(t, worker.ID.Valid)

	enq := &testutil.MockTaskEnqueuer{}
	f.w.SetEnqueuer(enq)

	for _, ev := range []runtime.ContainerEvent{
		f.routableEvent(f.app, "health_status: unhealthy"),
		f.routableEvent(f.app, "health_status: healthy"),
		f.routableEvent(f.app, "die"),
		f.routableEvent(child, "start"),
		f.workerEvent("start", nil),
	} {
		f.w.handleEvent(f.ctx, ev)
		require.Empty(t, enq.Tasks, "%s of %s must not reattach", ev.Status, ev.ContainerName)
	}

	for _, ev := range []string{"start", "restart"} {
		enq.Tasks = nil
		f.w.handleEvent(f.ctx, f.routableEvent(f.app, ev))
		require.Len(t, enq.Tasks, 1, ev)
		assert.Contains(t, string(enq.Tasks[0].Payload), pgUUIDToString(child.ID))
		assert.Contains(t, string(enq.Tasks[0].Payload), `"reattach":true`)
	}
}

// After a reboot no start event arrives: the API comes up after the containers.
func TestReconcileReattachesOnlyStrandedChildren(t *testing.T) {
	now := time.Now()
	up := func(at time.Time) *runtime.ContainerState {
		return &runtime.ContainerState{Status: "running", StartedAt: at}
	}
	f := seed(t)
	child := f.networkChild(t)
	for name, tc := range map[string]struct {
		child       *runtime.ContainerState
		childStatus string
		parent      *runtime.ContainerState
		want        int
	}{
		"older than the parent's run": {up(now.Add(-time.Hour)), status.ApplicationRunning, up(now), 1},
		"failed to start at boot":     {&runtime.ContainerState{Status: "exited"}, status.ApplicationRunning, up(now), 1},
		"attached: an API restart":    {up(now.Add(time.Second)), status.ApplicationRunning, up(now), 0},
		"stopped on purpose":          {&runtime.ContainerState{Status: "exited"}, status.ApplicationStopped, up(now), 0},
		"parent down: wait for start": {&runtime.ContainerState{Status: "exited"}, status.ApplicationRunning, &runtime.ContainerState{Status: "exited"}, 0},
	} {
		// One database for every case: each seed starts its own Postgres.
		t.Run(name, func(t *testing.T) {
			_, err := f.q.UpdateApplicationStatus(f.ctx, generated.UpdateApplicationStatusParams{ID: child.ID, Status: tc.childStatus})
			require.NoError(t, err)
			enq := &testutil.MockTaskEnqueuer{}
			w := New(&testutil.MockContainerRuntime{InspectStates: map[string]*runtime.ContainerState{
				f.app.Slug: tc.parent, child.Slug: tc.child,
			}}, f.q, nil)
			w.SetEnqueuer(enq)
			w.reconcile(f.ctx)
			assert.Len(t, enq.Tasks, tc.want)
		})
	}
}
