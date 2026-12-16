//go:build integration_docker

package docker

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/docker/docker/api/types/container"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/belune-hq/belune/internal/runtime"
)

// runToExit creates a container that runs `script`, starts it, waits for it to exit
// and returns the exit code and container ID. The container is removed on cleanup.
func runToExit(t *testing.T, c *Client, mounts []runtime.HostMount, script string) (int64, string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	id, err := c.CreateContainer(ctx, runtime.ContainerConfig{
		Name:       uniqueName(t, "hm"),
		Image:      testImage,
		Entrypoint: []string{},
		Cmd:        []string{"sh", "-c", script},
		HostMounts: mounts,
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = c.RemoveContainer(context.Background(), id) })
	require.NoError(t, c.StartContainer(ctx, id))
	waitC, errC := c.cli.ContainerWait(ctx, id, container.WaitConditionNotRunning)
	select {
	case res := <-waitC:
		return res.StatusCode, id
	case err := <-errC:
		require.NoError(t, err)
	}
	return -1, id
}

// ⛔ The silent-success trap: with legacy Binds a missing source is CREATED by the
// daemon and the container starts green. Through Mounts it must be refused, AND the
// directory must not appear.
func TestHostMountMissingSourceIsRefusedAndNotCreated(t *testing.T) {
	c := newTestClient(t)
	ensureTestImage(t, c)
	missing := filepath.Join(t.TempDir(), "meida") // a typo'd path under a real dir

	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	id, err := c.CreateContainer(ctx, runtime.ContainerConfig{
		Name:       uniqueName(t, "hm-missing"),
		Image:      testImage,
		Cmd:        []string{"true"},
		HostMounts: []runtime.HostMount{{Source: missing, Target: "/media", ReadOnly: true}},
	})
	if err == nil {
		_ = c.RemoveContainer(context.Background(), id)
	}
	require.Error(t, err, "a missing bind source must fail container creation")
	assert.Contains(t, err.Error(), "bind source path does not exist")
	_, statErr := os.Stat(missing)
	assert.True(t, os.IsNotExist(statErr), "the daemon must not have created the missing host directory")
}

func TestHostMountReadOnlyRefusesWrites(t *testing.T) {
	c := newTestClient(t)
	ensureTestImage(t, c)
	dir := t.TempDir()
	code, _ := runToExit(t, c, []runtime.HostMount{{Source: dir, Target: "/data", ReadOnly: true}}, "echo x > /data/f")
	assert.NotZero(t, code, "a write into a read-only mount must fail")
	_, err := os.Stat(filepath.Join(dir, "f"))
	assert.True(t, os.IsNotExist(err))
}

func TestHostMountReadWriteLandsOnHostAndSurvivesContainerRemoval(t *testing.T) {
	c := newTestClient(t)
	ensureTestImage(t, c)
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "existing"), []byte("keep"), 0o644))
	code, id := runToExit(t, c, []runtime.HostMount{{Source: dir, Target: "/data", ReadOnly: false}}, "echo hello > /data/written")
	require.Zero(t, code)
	b, err := os.ReadFile(filepath.Join(dir, "written"))
	require.NoError(t, err, "a write through a read-write mount lands in the host directory")
	assert.Equal(t, "hello\n", string(b))

	require.NoError(t, c.RemoveContainer(context.Background(), id))
	assert.FileExists(t, filepath.Join(dir, "written"), "removing the container leaves host files in place")
	assert.FileExists(t, filepath.Join(dir, "existing"))
}
