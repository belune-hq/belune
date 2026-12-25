//go:build integration_docker

package docker

import (
	"bytes"
	"context"
	"io"
	"testing"
	"time"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/image"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/belune-hq/belune/internal/runtime"
)

// netImage has a full iproute2 ("ip tuntap", which busybox lacks) and busybox httpd.
const netImage = "nicolaka/netshoot:v0.13"

func netCtx(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	t.Cleanup(cancel)
	return ctx
}

func ensureNetImage(t *testing.T, c *Client) {
	t.Helper()
	ctx := netCtx(t)
	if _, err := c.cli.ImageInspect(ctx, netImage); err == nil {
		return
	}
	rc, err := c.cli.ImagePull(ctx, netImage, image.PullOptions{})
	require.NoError(t, err)
	defer rc.Close()
	_, err = io.Copy(io.Discard, rc)
	require.NoError(t, err)
}

// hardened is the posture an app under the "minimal" profile runs in.
func hardened(cfg runtime.ContainerConfig) runtime.ContainerConfig {
	cfg.CapDrop = []string{"ALL"}
	cfg.SecurityOpt = []string{"no-new-privileges"}
	return cfg
}

func runNet(t *testing.T, c *Client, cfg runtime.ContainerConfig, script string) int64 {
	t.Helper()
	ctx := netCtx(t)
	cfg.Name, cfg.Image = uniqueName(t, "net"), netImage
	cfg.Entrypoint, cfg.Cmd = []string{}, []string{"sh", "-c", script}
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

func TestNetworkShareCapAddNetAdmin(t *testing.T) {
	c := newTestClient(t)
	ensureNetImage(t, c)
	const script = "ip link add d0 type dummy"
	assert.NotZero(t, runNet(t, c, hardened(runtime.ContainerConfig{}), script), "CapDrop ALL alone must refuse")
	assert.Zero(t, runNet(t, c, hardened(runtime.ContainerConfig{CapAdd: []string{"NET_ADMIN"}}), script))
}

func TestNetworkShareTunDevice(t *testing.T) {
	c := newTestClient(t)
	ensureNetImage(t, c)
	cfg := hardened(runtime.ContainerConfig{CapAdd: []string{"NET_ADMIN"}})
	assert.Zero(t, runNet(t, c, cfg, "test ! -e /dev/net/tun"), "absent without the device")
	cfg.Devices = []runtime.Device{{HostPath: "/dev/net/tun", ContainerPath: "/dev/net/tun", Permissions: "rwm"}}
	assert.Zero(t, runNet(t, c, cfg, "test -c /dev/net/tun && ip tuntap add mode tun t0"))
}

// serve starts a container serving body on port.
func serve(t *testing.T, c *Client, cfg runtime.ContainerConfig, body, port string) string {
	t.Helper()
	ctx := netCtx(t)
	cfg.Image, cfg.Entrypoint = netImage, []string{}
	grace := 1
	cfg.StopTimeout = &grace
	cfg.Cmd = []string{"sh", "-c", "mkdir -p /tmp/w && echo " + body + " > /tmp/w/index.html && cd /tmp/w && exec python3 -m http.server " + port}
	id, err := c.CreateContainer(ctx, cfg)
	require.NoError(t, err)
	t.Cleanup(func() { _ = c.RemoveContainer(context.Background(), id) })
	require.NoError(t, c.StartContainer(ctx, id))
	return id
}

// fetch runs one HTTP GET from inside container from, "" when it cannot.
func fetch(t *testing.T, c *Client, from, url string) string {
	t.Helper()
	var out bytes.Buffer
	code, err := c.ContainerExec(netCtx(t), from, []string{"curl", "-fsS", "-m", "3", url}, nil, &out, io.Discard)
	require.NoError(t, err)
	if code != 0 {
		return ""
	}
	return string(bytes.TrimSpace(out.Bytes()))
}

func eventually(t *testing.T, c *Client, from, url, want string) {
	t.Helper()
	require.Eventually(t, func() bool { return fetch(t, c, from, url) == want }, 30*time.Second, 300*time.Millisecond,
		"GET %s from %s should answer %q", url, from, want)
}

type shared struct {
	c                      *Client
	network, parent, child string
	observer               string
	parentCfg, childCfg    runtime.ContainerConfig
}

func newShared(t *testing.T) *shared {
	t.Helper()
	c := newTestClient(t)
	ensureNetImage(t, c)
	s := &shared{c: c, network: uniqueName(t, "netshare")}
	require.NoError(t, c.CreateNetwork(netCtx(t), s.network))
	// Registered first, so it runs after every container is gone.
	t.Cleanup(func() { _ = c.RemoveNetwork(context.Background(), s.network) })
	s.parent, s.child, s.observer = uniqueName(t, "vpn"), uniqueName(t, "torrent"), uniqueName(t, "observer")
	s.parentCfg = runtime.ContainerConfig{Name: s.parent, Network: s.network}
	s.childCfg = runtime.ContainerConfig{Name: s.child, JoinNetworkOf: s.parent}
	serve(t, c, s.parentCfg, "parent", "8081")
	serve(t, c, s.childCfg, "child", "9090")
	serve(t, c, runtime.ContainerConfig{Name: s.observer, Network: s.network}, "observer", "8000")
	eventually(t, c, s.child, "http://localhost:8081", "parent")
	eventually(t, c, s.observer, "http://"+s.parent+":9090", "child")
	return s
}

func (s *shared) recreate(t *testing.T, cfg runtime.ContainerConfig, body, port string) {
	t.Helper()
	ctx := netCtx(t)
	require.NoError(t, s.c.StopContainer(ctx, cfg.Name))
	require.NoError(t, s.c.RemoveContainer(ctx, cfg.Name))
	serve(t, s.c, cfg, body, port)
}

func TestNetworkShareJoin(t *testing.T) {
	s := newShared(t)
	info, err := s.c.cli.ContainerInspect(netCtx(t), s.child)
	require.NoError(t, err)
	assert.True(t, info.HostConfig.NetworkMode.IsContainer(), "%s", info.HostConfig.NetworkMode)
	assert.Empty(t, info.NetworkSettings.Networks, "the child has no address of its own")
	t.Logf("child NetworkMode: %s", info.HostConfig.NetworkMode)
}

// ⛔ The hazard, proven, and its fix: a recreated parent strands a running child.
func TestNetworkShareRecreatedParentStrandsTheChild(t *testing.T) {
	s := newShared(t)
	s.recreate(t, s.parentCfg, "parent", "8081")
	eventually(t, s.c, s.observer, "http://"+s.parent+":8081", "parent")

	st, err := s.c.InspectContainerState(netCtx(t), s.child)
	require.NoError(t, err)
	assert.Equal(t, "running", st.Status, "nothing reports the problem")
	assert.Empty(t, fetch(t, s.c, s.child, "http://localhost:8081"), "the child cannot reach the new parent")
	assert.Empty(t, fetch(t, s.c, s.observer, "http://"+s.parent+":9090"), "nobody can reach the child")

	s.recreate(t, s.childCfg, "child", "9090")
	eventually(t, s.c, s.child, "http://localhost:8081", "parent")
	eventually(t, s.c, s.observer, "http://"+s.parent+":9090", "child")

	parent, err := s.c.InspectContainerState(netCtx(t), s.parent)
	require.NoError(t, err)
	child, err := s.c.InspectContainerState(netCtx(t), s.child)
	require.NoError(t, err)
	assert.True(t, child.StartedAt.After(parent.StartedAt), "what reattaching is judged by")
}

// A restart keeps the container ID. Whether the child is stranded is recorded, not
// required: it is recreated either way.
func TestNetworkShareRestartedParent(t *testing.T) {
	s := newShared(t)
	require.NoError(t, s.c.RestartContainer(netCtx(t), s.parent, 1))
	eventually(t, s.c, s.observer, "http://"+s.parent+":8081", "parent")
	time.Sleep(2 * time.Second)
	t.Logf("after a parent RESTART: child reaches parent=%q, others reach child=%q",
		fetch(t, s.c, s.child, "http://localhost:8081"), fetch(t, s.c, s.observer, "http://"+s.parent+":9090"))
}

func TestNetworkShareGuard(t *testing.T) {
	c := newTestClient(t)
	for name, cfg := range map[string]runtime.ContainerConfig{
		"Ports":          {Ports: map[string]string{"1": "1"}},
		"PortBindings":   {PortBindings: []runtime.PortBinding{{HostPort: 1, ContainerPort: 1}}},
		"NetworkAliases": {NetworkAliases: []string{"x"}},
		"ExtraHosts":     {ExtraHosts: []string{"a:10.0.0.1"}},
		"Network":        {Network: "bridge"},
	} {
		cfg.Name, cfg.Image, cfg.JoinNetworkOf = uniqueName(t, "guard"), testImage, "no-such-parent"
		_, err := c.CreateContainer(netCtx(t), cfg)
		require.ErrorContains(t, err, "cannot be combined with "+name, "our guard's error, not Docker's")
	}
}
