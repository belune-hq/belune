package worker_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/belune-hq/belune/internal/runtime"
	"github.com/belune-hq/belune/internal/store/generated"
	"github.com/belune-hq/belune/internal/testutil"
)

func TestDeployCarriesRuntimeSettings(t *testing.T) {
	ctx := context.Background()
	require.NoError(t, testutil.TruncateAll(ctx, testPool))
	t.Cleanup(func() { _ = testutil.TruncateAll(ctx, testPool) })
	app, dep := seedApp(t)
	require.NoError(t, testQueries.SetApplicationRuntimeSettings(ctx, generated.SetApplicationRuntimeSettingsParams{
		ID: app.ID,
		RuntimeSettings: []byte(`{"shm_size_bytes":1073741824,"user":"1000:1000","init":true,"working_dir":"/srv",
			"stop_signal":"SIGQUIT","stop_grace_seconds":90,
			"ulimits":[{"name":"nofile","soft":1024,"hard":4096}],
			"extra_hosts":["db.local:10.0.0.5","host.docker.internal:host-gateway"]}`),
	}))
	app, err := testQueries.GetApplication(ctx, app.ID)
	require.NoError(t, err)

	rt := &testutil.MockContainerRuntime{}
	require.NoError(t, deploy(t, app, dep, rt, &testutil.MockProxyManager{}))
	require.NotEmpty(t, rt.CreateCalls)
	c := rt.CreateCalls[0]
	assert.EqualValues(t, 1<<30, c.ShmSize)
	assert.Equal(t, "1000:1000", c.User)
	require.NotNil(t, c.Init)
	assert.True(t, *c.Init)
	assert.Equal(t, "/srv", c.WorkingDir)
	assert.Equal(t, "SIGQUIT", c.StopSignal)
	require.NotNil(t, c.StopTimeout)
	assert.Equal(t, 90, *c.StopTimeout)
	assert.Equal(t, []runtime.Ulimit{{Name: "nofile", Soft: 1024, Hard: 4096}}, c.Ulimits)
	assert.Equal(t, []string{"db.local:10.0.0.5", "host.docker.internal:host-gateway"}, c.ExtraHosts)
}

// An app with no settings is exactly what it was before this feature, plus the 30s
// StopTimeout that lets StopContainer tell an application container from a helper.
func TestDeployWithoutRuntimeSettingsIsUnchangedExceptStopTimeout(t *testing.T) {
	ctx := context.Background()
	require.NoError(t, testutil.TruncateAll(ctx, testPool))
	t.Cleanup(func() { _ = testutil.TruncateAll(ctx, testPool) })
	app, dep := seedApp(t)
	rt := &testutil.MockContainerRuntime{}
	require.NoError(t, deploy(t, app, dep, rt, &testutil.MockProxyManager{}))
	require.NotEmpty(t, rt.CreateCalls)
	c := rt.CreateCalls[0]
	require.NotNil(t, c.StopTimeout)
	assert.Equal(t, 30, *c.StopTimeout)
	c.StopTimeout = nil
	assert.Zero(t, c.ShmSize)
	assert.Empty(t, c.User)
	assert.Nil(t, c.Init)
	assert.Empty(t, c.WorkingDir)
	assert.Empty(t, c.StopSignal)
	assert.Empty(t, c.Ulimits)
	assert.Empty(t, c.ExtraHosts)
}

func TestDeployExtraTmpfsReplacesTheProfilesEntry(t *testing.T) {
	ctx := context.Background()
	require.NoError(t, testutil.TruncateAll(ctx, testPool))
	t.Cleanup(func() { _ = testutil.TruncateAll(ctx, testPool) })
	app, dep := seedApp(t)
	require.NoError(t, testQueries.UpdateApplicationRuntime(ctx, generated.UpdateApplicationRuntimeParams{
		ID: app.ID, ReadonlyRootfs: true, ContainerCaps: "minimal",
	}))
	require.NoError(t, testQueries.SetApplicationRuntimeSettings(ctx, generated.SetApplicationRuntimeSettingsParams{
		ID:              app.ID,
		RuntimeSettings: []byte(`{"tmpfs":[{"path":"/tmp","options":"size=1g"},{"path":"/cache","options":"size=64m,mode=1777"}]}`),
	}))
	app, err := testQueries.GetApplication(ctx, app.ID)
	require.NoError(t, err)

	rt := &testutil.MockContainerRuntime{}
	require.NoError(t, deploy(t, app, dep, rt, &testutil.MockProxyManager{}))
	require.NotEmpty(t, rt.CreateCalls)
	assert.Equal(t, map[string]string{
		"/tmp":   "size=1g",            // replaced, not duplicated
		"/run":   "",                   // the profile's other entry survives
		"/cache": "size=64m,mode=1777", // added
	}, rt.CreateCalls[0].Tmpfs)
}
