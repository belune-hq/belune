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

func TestDeployMapsTheStoredDevices(t *testing.T) {
	ctx := context.Background()
	require.NoError(t, testutil.TruncateAll(ctx, testPool))
	t.Cleanup(func() { _ = testutil.TruncateAll(ctx, testPool) })
	app, dep := seedApp(t)
	require.NoError(t, testQueries.SetApplicationPrivileges(ctx, generated.SetApplicationPrivilegesParams{
		ID: app.ID, AdditionalCapabilities: []string{}, Devices: []string{"/dev/net/tun", "/dev/mem"},
	}))

	rt := &testutil.MockContainerRuntime{}
	require.NoError(t, deploy(t, app, dep, rt, &testutil.MockProxyManager{}))
	require.NotEmpty(t, rt.CreateCalls)
	assert.Equal(t, []runtime.Device{{HostPath: "/dev/net/tun", ContainerPath: "/dev/net/tun", Permissions: "rwm"}},
		rt.CreateCalls[0].Devices, "an unknown stored value is skipped, never passed to Docker")
}
