//go:build integration_docker

package docker

import (
	"bytes"
	"context"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/docker/docker/api/types/container"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/belune-hq/belune/internal/runtime"
)

// aliasRig mirrors a real install: Belune's own network sorts AFTER every project
// network, so without gateway priority the project network answers first.
type aliasRig struct {
	c              *Client
	infra, project string
	api, app       string
}

func newAliasRig(t *testing.T) *aliasRig {
	t.Helper()
	c := newTestClient(t)
	ensureNetImage(t, c)
	suffix := uniqueName(t, "alias")
	r := &aliasRig{c: c, infra: "zz-" + suffix + "-infra", project: "aa-" + suffix + "-project"}
	for _, n := range []string{r.infra, r.project} {
		require.NoError(t, c.CreateNetwork(netCtx(t), n))
		t.Cleanup(func() { _ = c.RemoveNetwork(context.Background(), n) })
	}
	platform := uniqueName(t, "platform")
	serve(t, c, runtime.ContainerConfig{Name: platform, Network: r.infra, NetworkAliases: []string{"postgres"}}, "platform", "80")
	r.app = uniqueName(t, "app")
	serve(t, c, runtime.ContainerConfig{Name: r.app, Network: r.project, NetworkAliases: []string{"postgres"}}, "app", "80")
	r.api = uniqueName(t, "api")
	serve(t, c, runtime.ContainerConfig{Name: r.api, Network: r.infra}, "api", "80")
	eventually(t, c, r.api, "http://postgres", "platform")
	return r
}

func (r *aliasRig) priority(t *testing.T) (endpointID string, priority int) {
	t.Helper()
	inspect, err := r.c.cli.ContainerInspect(netCtx(t), r.api)
	require.NoError(t, err)
	endpoint := inspect.NetworkSettings.Networks[r.project]
	require.NotNil(t, endpoint)
	return endpoint.EndpointID, endpoint.GwPriority
}

// The hazard: an app aliased like a platform name must not take over the API's
// lookups of it.
func TestNetworkAliasCannotTakeAPlatformName(t *testing.T) {
	r := newAliasRig(t)
	require.NoError(t, r.c.ConnectContainerToNetwork(netCtx(t), r.api, r.project))
	// The app is reachable on the project network by its own name...
	eventually(t, r.c, r.api, "http://"+r.app, "app")
	// ...and the platform name still means the platform.
	for range 10 {
		require.Equal(t, "platform", fetch(t, r.c, r.api, "http://postgres"))
	}
}

// An attachment made before this release has priority 0 and is re-made once.
func TestNetworkAliasReattachesALowPriorityEndpoint(t *testing.T) {
	r := newAliasRig(t)
	require.NoError(t, r.c.cli.NetworkConnect(netCtx(t), r.project, r.api, nil))
	eventually(t, r.c, r.api, "http://postgres", "app") // the hazard, measured

	start := time.Now()
	require.NoError(t, r.c.ConnectContainerToNetwork(netCtx(t), r.api, r.project))
	t.Logf("re-attach took %s", time.Since(start))
	id, priority := r.priority(t)
	assert.Equal(t, platformGwPriority, priority)
	eventually(t, r.c, r.api, "http://postgres", "platform")

	require.NoError(t, r.c.ConnectContainerToNetwork(netCtx(t), r.api, r.project))
	again, _ := r.priority(t)
	assert.Equal(t, id, again, "a second call must leave the endpoint alone")

	err := r.c.ConnectContainerToNetwork(netCtx(t), uniqueName(t, "absent"), r.project)
	assert.ErrorIs(t, err, runtime.ErrContainerNotFound)
}

func TestNetworkAliasResolvesForSiblings(t *testing.T) {
	r := newAliasRig(t)
	db, sibling := uniqueName(t, "db"), uniqueName(t, "sibling")
	serve(t, r.c, runtime.ContainerConfig{Name: db, Network: r.project}, "database", "80")
	serve(t, r.c, runtime.ContainerConfig{Name: sibling, Network: r.project}, "sibling", "80")
	eventually(t, r.c, sibling, "http://"+db, "database")
	require.Empty(t, fetch(t, r.c, sibling, "http://db"))

	require.NoError(t, r.c.SetNetworkAliases(netCtx(t), db, r.project, []string{"db"}))
	eventually(t, r.c, sibling, "http://db", "database")
	var out bytes.Buffer
	code, err := r.c.ContainerExec(netCtx(t), sibling, []string{"getent", "hosts", "db"}, nil, &out, io.Discard)
	require.NoError(t, err)
	assert.Zero(t, code)
	assert.Contains(t, out.String(), "db")

	require.NoError(t, r.c.SetNetworkAliases(netCtx(t), db, r.project, nil))
	require.Eventually(t, func() bool { return fetch(t, r.c, sibling, "http://db") == "" }, 30*time.Second, 300*time.Millisecond)
	eventually(t, r.c, sibling, "http://"+db, "database")
	require.NoError(t, r.c.SetNetworkAliases(netCtx(t), uniqueName(t, "absent"), r.project, nil))

}

// Changing an alias frees the old name: given to a second container at once, it
// resolves to that one alone. A stopped container still counts as a holder.
func TestNetworkAliasMovesCleanly(t *testing.T) {
	r := newAliasRig(t)
	first, second, sibling := uniqueName(t, "first"), uniqueName(t, "second"), uniqueName(t, "sibling")
	serve(t, r.c, runtime.ContainerConfig{Name: first, Network: r.project, NetworkAliases: []string{"api"}}, "first", "80")
	serve(t, r.c, runtime.ContainerConfig{Name: sibling, Network: r.project}, "sibling", "80")
	eventually(t, r.c, sibling, "http://api", "first")

	require.NoError(t, r.c.SetNetworkAliases(netCtx(t), first, r.project, []string{"v2"}))
	holders, err := r.c.NetworkAliasHolders(netCtx(t), r.project, "api")
	require.NoError(t, err)
	assert.Empty(t, holders)
	serve(t, r.c, runtime.ContainerConfig{Name: second, Network: r.project, NetworkAliases: []string{"api"}}, "second", "80")
	eventually(t, r.c, sibling, "http://api", "second")
	for range 10 {
		assert.Equal(t, "second", fetch(t, r.c, sibling, "http://api"))
	}

	timeout := 0
	require.NoError(t, r.c.cli.ContainerStop(netCtx(t), second, container.StopOptions{Timeout: &timeout}))
	holders, err = r.c.NetworkAliasHolders(netCtx(t), r.project, "api")
	require.NoError(t, err)
	assert.Equal(t, []string{second}, holders)
}

func runExecForm(t *testing.T, c *Client, cfg runtime.ContainerConfig) string {
	t.Helper()
	cfg.Name = uniqueName(t, "exec")
	id, err := c.CreateContainer(netCtx(t), cfg)
	require.NoError(t, err)
	t.Cleanup(func() { _ = c.RemoveContainer(context.Background(), id) })
	require.NoError(t, c.StartContainer(netCtx(t), id))
	return id
}

func running(t *testing.T, c *Client, id string) bool {
	t.Helper()
	inspect, err := c.cli.ContainerInspect(netCtx(t), id)
	require.NoError(t, err)
	return inspect.State.Running
}

// The exec form runs through the image's ENTRYPOINT; the shell form replaces it.
func TestExecFormKeepsTheEntrypoint(t *testing.T) {
	c := newTestClient(t)
	const postgres = "postgres:16-alpine"
	require.NoError(t, c.PullImage(netCtx(t), postgres, nil))
	env := map[string]string{"POSTGRES_PASSWORD": "pw"}
	args := []string{"postgres", "-c", "max_connections=37"}

	id := runExecForm(t, c, runtime.ContainerConfig{Image: postgres, Env: env, Cmd: args})
	var out bytes.Buffer
	require.Eventually(t, func() bool {
		out.Reset()
		code, err := c.ContainerExec(netCtx(t), id, []string{"env", "PGPASSWORD=pw", "psql", "-h", "127.0.0.1", "-U", "postgres", "-tAc", "SHOW max_connections"}, nil, &out, io.Discard)
		return err == nil && code == 0
	}, 60*time.Second, time.Second)
	assert.Equal(t, "37", strings.TrimSpace(out.String()))

	// The same words as a shell command skip docker-entrypoint.sh, so postgres
	// runs as root and refuses.
	shell := runExecForm(t, c, runtime.ContainerConfig{Image: postgres, Env: env,
		Entrypoint: []string{}, Cmd: []string{"sh", "-c", strings.Join(args, " ")}, RestartPolicy: "no"})
	require.Eventually(t, func() bool { return !running(t, c, shell) }, 30*time.Second, 300*time.Millisecond)
}

// An image with no shell runs in the exec form, and only in it.
func TestExecFormNeedsNoShell(t *testing.T) {
	c := newTestClient(t)
	const scratch = "hello-world:latest"
	require.NoError(t, c.PullImage(netCtx(t), scratch, nil))

	cfg := runtime.ContainerConfig{Image: scratch, Entrypoint: []string{}, Cmd: []string{"/hello"}, RestartPolicy: "no"}
	runExecForm(t, c, cfg)

	cfg.Name, cfg.Cmd = uniqueName(t, "exec"), []string{"sh", "-c", "/hello"}
	id, err := c.CreateContainer(netCtx(t), cfg)
	require.NoError(t, err)
	t.Cleanup(func() { _ = c.RemoveContainer(context.Background(), id) })
	assert.Error(t, c.StartContainer(netCtx(t), id))
}
