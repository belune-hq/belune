//go:build integration_docker

package docker

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/belune-hq/belune/internal/appports"
	"github.com/belune-hq/belune/internal/portproxy"
	"github.com/belune-hq/belune/internal/runtime"
)

// The port proxy is Belune's Caddy image running layer4. Nothing but a real daemon can
// prove that traffic flows through the published port, that the allowlist refuses, that
// UDP round-trips, and that a low port binds with every capability dropped.

const (
	socatImage = "alpine/socat:latest"
	// lowUDPPort is under 1024 on purpose: the proxy drops every capability, and it only
	// binds this because Docker sets ip_unprivileged_port_start=0 in container
	// namespaces. Fixed rather than free-picked because a test process cannot bind it to
	// check; it is an unassigned port.
	lowUDPPort = 1013
)

func caddyImageName() string {
	if v := os.Getenv("BELUNE_CADDY_IMAGE"); v != "" {
		return v
	}
	return "ghcr.io/belune-hq/belune-caddy:2"
}

type proxyRig struct {
	c       *Client
	network string
}

func newProxyRig(t *testing.T) *proxyRig {
	t.Helper()
	c := newTestClient(t)
	ensureTestImage(t, c)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	require.NoError(t, c.PullImage(ctx, caddyImageName(), nil), "the port proxy needs the Belune Caddy image")
	network := uniqueName(t, "ppnet")
	require.NoError(t, c.CreateNetwork(ctx, network))
	t.Cleanup(func() { _ = c.RemoveNetwork(context.Background(), network) })
	return &proxyRig{c: c, network: network}
}

func (r *proxyRig) run(t *testing.T, cfg runtime.ContainerConfig) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	id, err := r.c.CreateContainer(ctx, cfg)
	require.NoError(t, err)
	t.Cleanup(func() { _ = r.c.RemoveContainer(context.Background(), id) })
	require.NoError(t, r.c.StartContainer(ctx, id))
	return id
}

// httpUpstream serves `body` on :8080 under `alias`.
func (r *proxyRig) httpUpstream(t *testing.T, alias, body string) string {
	t.Helper()
	return r.run(t, runtime.ContainerConfig{
		Name: uniqueName(t, "up"), Image: testImage, Network: r.network, NetworkAliases: []string{alias},
		Entrypoint: []string{}, Cmd: []string{"sh", "-c", "mkdir /www && echo " + body + " > /www/index.html && exec httpd -f -p 8080 -h /www"},
	})
}

// proxy starts the port proxy for `ports`, forwarding to `alias`.
func (r *proxyRig) proxy(t *testing.T, alias string, ports []appports.Port) string {
	t.Helper()
	validated, err := appports.Validate(ports)
	require.NoError(t, err)
	gateways, err := portproxy.Gateways(context.Background(), r.c, r.network)
	require.NoError(t, err)
	cfg, _, err := portproxy.ContainerConfig(uniqueName(t, "pp"), caddyImageName(), r.network, "11111111-1111-4111-8111-111111111111", alias, gateways, validated)
	require.NoError(t, err)
	return r.run(t, cfg)
}

func freeTCPPort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer func() { _ = l.Close() }()
	return l.Addr().(*net.TCPAddr).Port
}

func freeUDPPort(t *testing.T) int {
	t.Helper()
	l, err := net.ListenPacket("udp", "127.0.0.1:0")
	require.NoError(t, err)
	defer func() { _ = l.Close() }()
	return l.LocalAddr().(*net.UDPAddr).Port
}

func tcpPort(host, ctr int, access string, cidrs ...string) appports.Port {
	return appports.Port{Protocol: "tcp", HostPort: host, ContainerPort: ctr, Access: access, AllowCIDRs: cidrs}
}

// get returns the body served through the proxy's published port.
func get(port int) (string, error) {
	client := http.Client{Timeout: 3 * time.Second}
	resp, err := client.Get(fmt.Sprintf("http://127.0.0.1:%d/", port))
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(resp.Body)
	return strings.TrimSpace(string(b)), err
}

func eventuallyGet(t *testing.T, port int, want string) {
	t.Helper()
	var last string
	var lastErr error
	require.Eventually(t, func() bool {
		last, lastErr = get(port)
		return lastErr == nil && last == want
	}, 45*time.Second, 300*time.Millisecond, "wanted %q through port %d, last: %q, %v", want, port, last, lastErr)
}

// Allow-all flows; an allowlist that does not match the client closes the connection.
func TestPortProxyTCPAllowlist(t *testing.T) {
	r := newProxyRig(t)
	alias := uniqueName(t, "alias")
	r.httpUpstream(t, alias, "hello-tcp")

	open, closed := freeTCPPort(t), freeTCPPort(t)
	r.proxy(t, alias, []appports.Port{tcpPort(open, 8080, "public", "0.0.0.0/0", "::/0")})
	r.proxy(t, alias, []appports.Port{tcpPort(closed, 8080, "public", "10.255.255.255/32")})

	eventuallyGet(t, open, "hello-tcp")

	// The listener is up (a connection is accepted) but no route matches the client, so
	// nothing is forwarded. Proven against the first proxy having just worked, so a
	// refusal here is the matcher and not a proxy that never started.
	require.Eventually(t, func() bool {
		conn, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", closed), time.Second)
		if err != nil {
			return false
		}
		_ = conn.Close()
		return true
	}, 45*time.Second, 300*time.Millisecond, "the second proxy never published its port")
	body, err := get(closed)
	assert.Error(t, err, "a client outside the allowlist must not be served, got %q", body)
	assert.Empty(t, body)
}

func echoUDP(port int, msg string) (string, error) {
	conn, err := net.Dial("udp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		return "", err
	}
	defer func() { _ = conn.Close() }()
	_ = conn.SetDeadline(time.Now().Add(2 * time.Second))
	if _, err := conn.Write([]byte(msg)); err != nil {
		return "", err
	}
	buf := make([]byte, 256)
	n, err := conn.Read(buf)
	return string(buf[:n]), err
}

// UDP was not spiked by the design; this is where it is proven, on a port under 1024.
func TestPortProxyUDPRoundTripOnALowPort(t *testing.T) {
	r := newProxyRig(t)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	require.NoError(t, r.c.PullImage(ctx, socatImage, nil))

	alias := uniqueName(t, "alias")
	r.run(t, runtime.ContainerConfig{
		Name: uniqueName(t, "echo"), Image: socatImage, Network: r.network, NetworkAliases: []string{alias},
		Entrypoint: []string{"socat"}, Cmd: []string{"UDP-RECVFROM:5000,fork", "EXEC:cat"},
	})
	proxyID := r.proxy(t, alias, []appports.Port{
		{Protocol: "udp", HostPort: lowUDPPort, ContainerPort: 5000, Access: "public", AllowCIDRs: []string{"0.0.0.0/0"}},
	})

	require.Eventually(t, func() bool {
		got, err := echoUDP(lowUDPPort, "ping")
		return err == nil && got == "ping"
	}, 45*time.Second, 500*time.Millisecond, "a datagram must round-trip through the proxy")

	// The point of the low port: every capability is dropped and it still bound.
	info, err := r.c.cli.ContainerInspect(ctx, proxyID)
	require.NoError(t, err)
	assert.Equal(t, []string{"ALL"}, []string(info.HostConfig.CapDrop))
	assert.Equal(t, []string{"CAP_NET_BIND_SERVICE"}, []string(info.HostConfig.CapAdd), // inspect prints the CAP_ form

		"the caddy binary carries cap_net_bind_service as a file capability; without it the exec is refused")
	assert.True(t, info.HostConfig.ReadonlyRootfs)
	assert.True(t, info.State.Running)
}

func TestPortProxyUDPAllowlistRefuses(t *testing.T) {
	r := newProxyRig(t)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	require.NoError(t, r.c.PullImage(ctx, socatImage, nil))

	alias := uniqueName(t, "alias")
	r.run(t, runtime.ContainerConfig{
		Name: uniqueName(t, "echo"), Image: socatImage, Network: r.network, NetworkAliases: []string{alias},
		Entrypoint: []string{"socat"}, Cmd: []string{"UDP-RECVFROM:5000,fork", "EXEC:cat"},
	})
	open, shut := freeUDPPort(t), freeUDPPort(t)
	r.proxy(t, alias, []appports.Port{{Protocol: "udp", HostPort: open, ContainerPort: 5000, Access: "public", AllowCIDRs: []string{"0.0.0.0/0"}}})
	r.proxy(t, alias, []appports.Port{{Protocol: "udp", HostPort: shut, ContainerPort: 5000, Access: "public", AllowCIDRs: []string{"10.255.255.255/32"}}})

	require.Eventually(t, func() bool {
		got, err := echoUDP(open, "ping")
		return err == nil && got == "ping"
	}, 45*time.Second, 500*time.Millisecond)
	// The second proxy has had as long to start as the first.
	got, err := echoUDP(shut, "ping")
	assert.Error(t, err, "a client outside the allowlist must get no reply, got %q", got)
}

// The rolling-deploy property: the proxy forwards to an alias, and a new generation
// takes the alias over without the proxy being touched.
func TestPortProxyFollowsTheAliasToAReplacementBackend(t *testing.T) {
	r := newProxyRig(t)
	alias := uniqueName(t, "alias")
	first := r.httpUpstream(t, alias, "generation-1")
	port := freeTCPPort(t)
	r.proxy(t, alias, []appports.Port{tcpPort(port, 8080, "public", "0.0.0.0/0")})
	eventuallyGet(t, port, "generation-1")

	require.NoError(t, r.c.RemoveContainer(context.Background(), first))
	r.httpUpstream(t, alias, "generation-2")
	eventuallyGet(t, port, "generation-2")
}

// `local` is enforced by where the port is published, not by the allowlist.
func TestPortProxyLocalPublishesOnLoopbackOnly(t *testing.T) {
	r := newProxyRig(t)
	alias := uniqueName(t, "alias")
	localPort, publicPort := freeTCPPort(t), freeTCPPort(t)
	localID := r.proxy(t, alias, []appports.Port{tcpPort(localPort, 8080, "local")})
	publicID := r.proxy(t, alias, []appports.Port{tcpPort(publicPort, 8080, "public", "0.0.0.0/0")})

	ctx := context.Background()
	hostIPs := func(id string) []string {
		info, err := r.c.cli.ContainerInspect(ctx, id)
		require.NoError(t, err)
		var ips []string
		for _, bs := range info.HostConfig.PortBindings {
			for _, b := range bs {
				ips = append(ips, b.HostIP)
			}
		}
		return ips
	}
	assert.Equal(t, []string{"127.0.0.1"}, hostIPs(localID), "a local port must bind loopback only")
	for _, ip := range hostIPs(publicID) {
		assert.NotEqual(t, "127.0.0.1", ip, "a public port binds every interface")
	}
}

// A host port something else holds fails the proxy's start. The container is kept so
// Docker's own error is what the API shows.
func TestPortProxyHostPortInUseSurfacesDockersError(t *testing.T) {
	r := newProxyRig(t)
	alias := uniqueName(t, "alias")
	port := freeTCPPort(t)
	holder := r.proxy(t, alias, []appports.Port{tcpPort(port, 8080, "local")})
	_ = holder

	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	cfg, _, err := portproxy.ContainerConfig(uniqueName(t, "pp2"), caddyImageName(), r.network, "11111111-1111-4111-8111-111111111111", alias, nil,
		[]appports.Port{tcpPort(port, 8080, "local")})
	require.NoError(t, err)
	id, err := r.c.CreateContainer(ctx, cfg)
	require.NoError(t, err)
	t.Cleanup(func() { _ = r.c.RemoveContainer(context.Background(), id) })
	require.Error(t, r.c.StartContainer(ctx, id), "the host port is held")

	st, err := r.c.InspectContainerState(ctx, cfg.Name)
	require.NoError(t, err)
	require.NotNil(t, st)
	state := portproxy.Describe(st)
	assert.Equal(t, portproxy.StateFailed, state.State)
	assert.Contains(t, strings.ToLower(state.Error), "port", "Docker's reason reaches the caller: %q", state.Error)
	assert.Equal(t, "11111111-1111-4111-8111-111111111111", st.Labels[runtime.LabelPortProxyFor])
	assert.NotContains(t, st.Labels, runtime.LabelApplicationID)

	missing, err := r.c.InspectContainerState(ctx, uniqueName(t, "nope"))
	require.NoError(t, err)
	assert.Nil(t, missing, "an absent container is (nil, nil), not an error")
}

// ⛔ Docker's userland proxy forwards a loopback client FROM the network's gateway. An
// allowlist that contains the gateway (here: the network's own subnet) would admit it
// without naming it; the gateway guard must refuse it, while an explicit allow-everyone
// still serves it.
//
// ⚠️ Only a Linux daemon forwards loopback traffic as the gateway. Docker Desktop and
// OrbStack on a Mac deliver it from some other address, where this test passes with or
// without the guard; CI is where it can fail. Verified by hand on a Linux daemon
// (docker:dind): without the guard the loopback request is served, with it it is refused.
func TestPortProxyAllowlistContainingTheGatewayDoesNotAdmitLoopback(t *testing.T) {
	r := newProxyRig(t)
	alias := uniqueName(t, "alias")
	r.httpUpstream(t, alias, "hello-gw")

	nets, err := r.c.ListNetworks(context.Background())
	require.NoError(t, err)
	var subnets []string
	for _, n := range nets {
		if n.Name == r.network {
			subnets = n.Subnets
		}
	}
	require.NotEmpty(t, subnets, "the test network has a subnet")

	guarded, everyone := freeTCPPort(t), freeTCPPort(t)
	r.proxy(t, alias, []appports.Port{tcpPort(everyone, 8080, "public", "0.0.0.0/0")})
	r.proxy(t, alias, []appports.Port{tcpPort(guarded, 8080, "public", subnets...)})

	eventuallyGet(t, everyone, "hello-gw")
	require.Eventually(t, func() bool {
		conn, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", guarded), time.Second)
		if err != nil {
			return false
		}
		_ = conn.Close()
		return true
	}, 45*time.Second, 300*time.Millisecond, "the guarded proxy never published its port")
	body, err := get(guarded)
	assert.Error(t, err, "a loopback client arrives as the gateway and was never named by the allowlist; got %q", body)
}
