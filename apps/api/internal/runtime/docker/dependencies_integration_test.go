//go:build integration_docker

package docker

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/belune-hq/belune/internal/depwait"
	"github.com/belune-hq/belune/internal/runtime"
)

// ⛔⛔ The reason the dependency wait exists: a database's container is "running" long
// before it accepts connections. Start a real Postgres on a fresh data directory (so
// first-boot init runs) and watch the same TCP probe the deploy worker uses. A
// readiness check that only read the container's state would pass at the first sample
// and this test would fail on its first assertion.
func TestDependenciesDatabaseReadinessDiscriminatesInit(t *testing.T) {
	c := newTestClient(t)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	const image = "postgres:17-alpine"
	require.NoError(t, c.PullImage(ctx, image, nil))

	id, err := c.CreateContainer(ctx, runtime.ContainerConfig{
		Name:  uniqueName(t, "dep-pg"),
		Image: image,
		Env:   map[string]string{"POSTGRES_PASSWORD": "x"},
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = c.RemoveContainer(context.Background(), id) })
	require.NoError(t, c.StartContainer(ctx, id))

	// The container's own address on the bridge, not a published port: Docker's
	// userland proxy accepts a connection on a published port whatever is behind it, and
	// production dials the container by name on the project network, with no proxy.
	info, err := c.cli.ContainerInspect(ctx, id)
	require.NoError(t, err)
	var ip string
	for _, n := range info.NetworkSettings.Networks {
		ip = n.IPAddress
		break
	}
	require.NotEmpty(t, ip, "the container has no address")
	addr := ip + ":5432"

	var notReadyWhileRunning, ready bool
	deadline := time.Now().Add(2 * time.Minute)
	for time.Now().Before(deadline) {
		st, err := c.InspectContainerState(ctx, id)
		require.NoError(t, err)
		require.Equal(t, "running", st.Status, "the container must stay up through init")
		if depwait.DialTCP(ctx, addr) {
			ready = true
			break
		}
		// "running" and not accepting connections: exactly the state a status-only
		// check would have called ready.
		notReadyWhileRunning = true
		time.Sleep(100 * time.Millisecond)
	}
	assert.True(t, notReadyWhileRunning, "the probe never said not-ready while the container was already running; it would not discriminate")
	assert.True(t, ready, "the probe never saw Postgres accept connections")
}
