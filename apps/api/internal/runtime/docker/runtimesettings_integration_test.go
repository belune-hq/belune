//go:build integration_docker

package docker

import (
	"context"
	"testing"
	"time"

	"github.com/docker/docker/api/types/container"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/belune-hq/belune/internal/runtime"
)

// runCfgToExit runs cfg (Image, Name and Cmd filled in here) to exit and returns its
// exit code. The container is removed on cleanup.
func runCfgToExit(t *testing.T, c *Client, cfg runtime.ContainerConfig, script string) int64 {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	cfg.Name = uniqueName(t, "rs")
	cfg.Image = testImage
	cfg.Entrypoint = []string{}
	cfg.Cmd = []string{"sh", "-c", script}
	id, err := c.CreateContainer(ctx, cfg)
	require.NoError(t, err)
	t.Cleanup(func() { _ = c.RemoveContainer(context.Background(), id) })
	require.NoError(t, c.StartContainer(ctx, id))
	waitC, errC := c.cli.ContainerWait(ctx, id, container.WaitConditionNotRunning)
	select {
	case res := <-waitC:
		return res.StatusCode
	case err := <-errC:
		require.NoError(t, err)
	}
	return -1
}

func TestRuntimeSettingsShmUserUlimitExtraHost(t *testing.T) {
	c := newTestClient(t)
	ensureTestImage(t, c)
	yes := true
	cfg := runtime.ContainerConfig{
		ShmSize:    512 << 20,
		User:       "1234:5678",
		Init:       &yes,
		WorkingDir: "/tmp",
		Ulimits:    []runtime.Ulimit{{Name: "nofile", Soft: 2048, Hard: 4096}},
		ExtraHosts: []string{"db.rs.test:10.9.8.7"},
	}
	script := `
[ "$(df -m /dev/shm | awk 'NR==2{print $2}')" = 512 ] || { echo shm; exit 11; }
[ "$(id -u)" = 1234 ] || { echo uid; exit 12; }
[ "$(id -g)" = 5678 ] || { echo gid; exit 13; }
[ "$(ulimit -n)" = 2048 ] || { echo ulimit; exit 14; }
grep -q 'db.rs.test' /etc/hosts && grep -q '10.9.8.7' /etc/hosts || { echo hosts; exit 15; }
[ "$(pwd)" = /tmp ] || { echo wd; exit 16; }
# PID 1 is the init process (docker-init / tini), not this shell.
[ "$(cat /proc/1/cmdline | tr '\0' ' ' | cut -c1-9)" != "sh -c " ] || { echo init; exit 17; }
`
	assert.Zero(t, runCfgToExit(t, c, cfg, script), "the settings must be visible inside the container (exit code names the failing check)")
}

// ⛔ The grace is the container's own: a container that ignores SIGTERM with a 3s
// StopTimeout must come down in about 3s, not the 30s StopContainer used to hard-code.
func TestRuntimeSettingsStopContainerHonoursTheContainersGrace(t *testing.T) {
	c := newTestClient(t)
	ensureTestImage(t, c)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	grace := 3
	id, err := c.CreateContainer(ctx, runtime.ContainerConfig{
		Name: uniqueName(t, "rs-stop"), Image: testImage, Entrypoint: []string{},
		Cmd:         []string{"sh", "-c", "trap '' TERM; while true; do sleep 1; done"},
		StopTimeout: &grace,
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = c.RemoveContainer(context.Background(), id) })
	require.NoError(t, c.StartContainer(ctx, id))
	time.Sleep(time.Second) // let the trap install

	start := time.Now()
	require.NoError(t, c.StopContainer(ctx, id))
	took := time.Since(start)
	assert.GreaterOrEqual(t, took, 2*time.Second, "it ignored SIGTERM, so it waited out the grace")
	assert.Less(t, took, 15*time.Second, "the container's 3s grace, not the old fixed 30s")
}

// A container with no StopTimeout still gets 30. Asserted from what the daemon
// holds and what stopTimeoutFor chooses, without waiting 30 seconds.
func TestRuntimeSettingsContainerWithoutStopTimeoutKeepsThirty(t *testing.T) {
	c := newTestClient(t)
	ensureTestImage(t, c)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	id, err := c.CreateContainer(ctx, runtime.ContainerConfig{
		Name: uniqueName(t, "rs-nograce"), Image: testImage, Cmd: []string{"true"},
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = c.RemoveContainer(context.Background(), id) })
	info, err := c.cli.ContainerInspect(ctx, id)
	require.NoError(t, err)
	assert.Nil(t, info.Config.StopTimeout)
	got := c.stopTimeoutFor(ctx, id)
	require.NotNil(t, got)
	assert.Equal(t, 30, *got)

	// And a container that carries one defers to Docker (nil).
	grace := 90
	id2, err := c.CreateContainer(ctx, runtime.ContainerConfig{
		Name: uniqueName(t, "rs-grace"), Image: testImage, Cmd: []string{"true"}, StopTimeout: &grace,
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = c.RemoveContainer(context.Background(), id2) })
	assert.Nil(t, c.stopTimeoutFor(ctx, id2))
	info, err = c.cli.ContainerInspect(ctx, id2)
	require.NoError(t, err)
	require.NotNil(t, info.Config.StopTimeout)
	assert.Equal(t, 90, *info.Config.StopTimeout)
}
