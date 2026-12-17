//go:build integration_docker

package docker

import (
	"context"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/docker/docker/pkg/stdcopy"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/belune-hq/belune/internal/runtime"
)

func runJobContainer(t *testing.T, c *Client, restartPolicy, script string) (id string, exit int) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	ensureTestImage(t, c)
	id, err := c.CreateContainer(ctx, runtime.ContainerConfig{
		Name: uniqueName(t, "job"), Image: testImage, Entrypoint: []string{},
		Cmd: []string{"sh", "-c", script}, RestartPolicy: restartPolicy,
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = c.RemoveContainer(context.Background(), id) })
	require.NoError(t, c.StartContainer(ctx, id))
	exit, err = c.WaitContainer(ctx, id)
	require.NoError(t, err)
	return id, exit
}

func containerOutput(t *testing.T, c *Client, id string) string {
	t.Helper()
	rc, err := c.ContainerLogs(context.Background(), id, false)
	require.NoError(t, err)
	defer rc.Close()
	var out, errOut strings.Builder
	_, err = stdcopy.StdCopy(&out, &errOut, rc)
	if err != nil { // a TTY-less container is multiplexed; fall back to raw
		raw, _ := io.ReadAll(rc)
		return string(raw)
	}
	return out.String() + errOut.String()
}

// ⛔⛔ A job that exited 0 must NOT be restarted: with Docker's unless-stopped policy a
// container that exits cleanly is started again, forever. The container must also stay
// present, with its output, so the Logs tab can show the last run.
func TestJobContainerIsNotRestartedAndKeepsItsLogs(t *testing.T) {
	c := newTestClient(t)
	id, exit := runJobContainer(t, c, "no", "echo migrated-42; exit 0")
	assert.Zero(t, exit)

	// Long enough that a restart policy would have fired at least once.
	time.Sleep(4 * time.Second)
	ctx := context.Background()
	st, err := c.InspectContainerState(ctx, id)
	require.NoError(t, err)
	require.NotNil(t, st, "the finished job's container must still be there")
	assert.Equal(t, "no", st.RestartPolicy)
	assert.Equal(t, "exited", st.Status)
	assert.Zero(t, st.RestartCount)
	assert.Contains(t, containerOutput(t, c, id), "migrated-42", "the job's output must survive its exit")
}

// The control for the test above: without the explicit policy the daemon is given
// unless-stopped, which is the behaviour the field exists to override.
func TestJobDefaultPolicyIsTheServiceOne(t *testing.T) {
	c := newTestClient(t)
	id, _ := runJobContainer(t, c, "", "exit 0")
	st, err := c.InspectContainerState(context.Background(), id)
	require.NoError(t, err)
	assert.Equal(t, "unless-stopped", st.RestartPolicy, "an empty RestartPolicy must keep today's behaviour")
}

func TestJobNonZeroExitIsReported(t *testing.T) {
	c := newTestClient(t)
	id, exit := runJobContainer(t, c, "no", "echo boom >&2; exit 1")
	assert.Equal(t, 1, exit)
	assert.Contains(t, containerOutput(t, c, id), "boom")
	_, exit = runJobContainer(t, c, "no", "exit 3")
	assert.Equal(t, 3, exit)
}

// WaitContainer on a container that has not exited honours the caller's context and
// leaves the container running: the caller decides what a timeout means.
func TestJobWaitHonoursTheContextAndDoesNotStopTheContainer(t *testing.T) {
	c := newTestClient(t)
	ensureTestImage(t, c)
	ctx := context.Background()
	id, err := c.CreateContainer(ctx, runtime.ContainerConfig{
		Name: uniqueName(t, "job-slow"), Image: testImage, Entrypoint: []string{},
		Cmd: []string{"sh", "-c", "sleep 60"}, RestartPolicy: "no",
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = c.RemoveContainer(context.Background(), id) })
	require.NoError(t, c.StartContainer(ctx, id))

	wctx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
	defer cancel()
	_, err = c.WaitContainer(wctx, id)
	require.Error(t, err)
	st, err := c.InspectContainerState(ctx, id)
	require.NoError(t, err)
	assert.Equal(t, "running", st.Status)
}
