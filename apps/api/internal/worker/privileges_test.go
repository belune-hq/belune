package worker_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/belune-hq/belune/internal/store/generated"
	"github.com/belune-hq/belune/internal/testutil"
)

// Goes through the real loadApplication (the deploy task reads the row itself), so a
// column missing from its hand-mapped copy is caught here.
func TestDeployCarriesAdditionalCapabilities(t *testing.T) {
	ctx := context.Background()
	require.NoError(t, testutil.TruncateAll(ctx, testPool))
	t.Cleanup(func() { _ = testutil.TruncateAll(ctx, testPool) })
	app, dep := seedApp(t)
	require.NoError(t, testQueries.SetApplicationPrivileges(ctx, generated.SetApplicationPrivilegesParams{
		ID: app.ID, AdditionalCapabilities: []string{"NET_ADMIN", "NET_RAW"}, Devices: []string{},
	}))
	require.NoError(t, testQueries.UpdateApplicationRuntime(ctx, generated.UpdateApplicationRuntimeParams{
		ID: app.ID, ReadonlyRootfs: true, ContainerCaps: "minimal",
	}))

	rt := &testutil.MockContainerRuntime{}
	require.NoError(t, deploy(t, app, dep, rt, &testutil.MockProxyManager{}))
	require.NotEmpty(t, rt.CreateCalls)
	c := rt.CreateCalls[0]
	assert.Equal(t, []string{"NET_ADMIN", "NET_RAW"}, c.CapAdd)
	assert.Equal(t, []string{"ALL"}, c.CapDrop, "the profile still drops everything first")
	assert.Equal(t, []string{"no-new-privileges"}, c.SecurityOpt)
}
