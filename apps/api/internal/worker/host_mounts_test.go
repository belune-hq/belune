package worker_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/belune-hq/belune/internal/runtime"
	"github.com/belune-hq/belune/internal/service"
	"github.com/belune-hq/belune/internal/status"
	"github.com/belune-hq/belune/internal/store/generated"
	"github.com/belune-hq/belune/internal/testutil"
)

func TestDeployCarriesHostMountsWithReadOnlyFlag(t *testing.T) {
	ctx := context.Background()
	require.NoError(t, testutil.TruncateAll(ctx, testPool))
	t.Cleanup(func() { _ = testutil.TruncateAll(ctx, testPool) })
	app, dep := seedApp(t)
	for _, m := range []generated.CreateApplicationHostMountParams{
		{ApplicationID: app.ID, HostPath: "/mnt/media", MountPath: "/media", ReadOnly: true},
		{ApplicationID: app.ID, HostPath: "/srv/out", MountPath: "/out", ReadOnly: false},
	} {
		_, err := testQueries.CreateApplicationHostMount(ctx, m)
		require.NoError(t, err)
	}
	rt := &testutil.MockContainerRuntime{}
	require.NoError(t, deploy(t, app, dep, rt, &testutil.MockProxyManager{}))
	require.NotEmpty(t, rt.CreateCalls)
	assert.ElementsMatch(t, []runtime.HostMount{
		{Source: "/mnt/media", Target: "/media", ReadOnly: true},
		{Source: "/srv/out", Target: "/out", ReadOnly: false},
	}, rt.CreateCalls[0].HostMounts)
	assert.Empty(t, rt.CreateCalls[0].Volumes, "a host path is never treated as a Docker volume")
	assert.Empty(t, rt.CreateCalls[0].ReadOnlyBinds, "and never goes through the Binds-backed file-mount path")
}

// Untrusted PR code must never get a host path: a preview is its own application
// row, created without the parent's mounts.
func TestPreviewApplicationGetsNoHostMounts(t *testing.T) {
	ctx := context.Background()
	require.NoError(t, testutil.TruncateAll(ctx, testPool))
	t.Cleanup(func() { _ = testutil.TruncateAll(ctx, testPool) })
	parent, _ := seedApp(t)
	_, err := testQueries.CreateApplicationHostMount(ctx, generated.CreateApplicationHostMountParams{
		ApplicationID: parent.ID, HostPath: "/mnt/media", MountPath: "/media", ReadOnly: false,
	})
	require.NoError(t, err)

	h := newTestHandler(&testutil.MockContainerRuntime{}, nil)
	svc := service.NewApplicationService(testPool, testQueries, h.Runtimes, h.Keyring, t.TempDir(), nil)
	project, err := testQueries.GetProject(ctx, parent.ProjectID)
	require.NoError(t, err)
	preview, created, err := svc.FindOrCreatePreview(ctx, parent, project.Slug, "par", "feat/x", "feat-x")
	require.NoError(t, err)
	require.True(t, created)
	require.NotEqual(t, parent.ID, preview.ID)

	rows, err := testQueries.ListApplicationHostMounts(ctx, preview.ID)
	require.NoError(t, err)
	require.Empty(t, rows)

	dep, err := testQueries.CreateDeployment(ctx, generated.CreateDeploymentParams{
		ApplicationID: preview.ID, Status: status.DeploymentPending, TriggeredBy: "manual",
	})
	require.NoError(t, err)
	rt := &testutil.MockContainerRuntime{}
	require.NoError(t, deploy(t, preview, dep, rt, &testutil.MockProxyManager{}))
	require.NotEmpty(t, rt.CreateCalls)
	assert.Empty(t, rt.CreateCalls[0].HostMounts, "a preview's container carries no host mounts")
}
