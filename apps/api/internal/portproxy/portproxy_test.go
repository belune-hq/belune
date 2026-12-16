package portproxy

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/belune-hq/belune/internal/appports"
	"github.com/belune-hq/belune/internal/runtime"
)

func samplePorts() []appports.Port {
	return []appports.Port{
		{Protocol: "tcp", HostPort: 25565, ContainerPort: 25565, Access: "local", AllowCIDRs: []string{}},
		{Protocol: "udp", HostPort: 51820, ContainerPort: 5000, Access: "public", AllowCIDRs: []string{"10.0.0.0/8", "::/0"}},
	}
}

func render(t *testing.T, ports []appports.Port) map[string]any {
	t.Helper()
	b, err := RenderConfig("my-app", ports, nil)
	require.NoError(t, err)
	var out map[string]any
	require.NoError(t, json.Unmarshal(b, &out))
	return out
}

func servers(cfg map[string]any) map[string]any {
	return cfg["apps"].(map[string]any)["layer4"].(map[string]any)["servers"].(map[string]any)
}

func TestRenderConfig_OneServerPerPortForwardingToTheAlias(t *testing.T) {
	cfg := render(t, samplePorts())
	assert.Equal(t, true, cfg["admin"].(map[string]any)["disabled"], "no admin endpoint: nothing here needs it")
	s := servers(cfg)
	require.Len(t, s, 2)

	tcp := s["tcp-25565"].(map[string]any)
	assert.Equal(t, []any{"tcp/:25565"}, tcp["listen"])
	handler := tcp["routes"].([]any)[0].(map[string]any)["handle"].([]any)[0].(map[string]any)
	assert.Equal(t, "proxy", handler["handler"])
	assert.Equal(t, []any{"tcp/my-app:25565"}, handler["upstreams"].([]any)[0].(map[string]any)["dial"])

	udp := s["udp-51820"].(map[string]any)
	assert.Equal(t, []any{"udp/:51820"}, udp["listen"], "the container listens on the host port's number")
	uh := udp["routes"].([]any)[0].(map[string]any)["handle"].([]any)[0].(map[string]any)
	assert.Equal(t, []any{"udp/my-app:5000"}, uh["upstreams"].([]any)[0].(map[string]any)["dial"], "UDP forwards as UDP, to the application port")
}

// The allowlist IS the control for a public port.
func TestRenderConfig_PublicPortsCarryTheAllowlistAndLocalOnesNone(t *testing.T) {
	s := servers(render(t, samplePorts()))

	pub := s["udp-51820"].(map[string]any)["routes"].([]any)[0].(map[string]any)
	match, ok := pub["match"].([]any)
	require.True(t, ok, "a public port must have a matcher, or it is open to the world")
	assert.Equal(t, []any{"10.0.0.0/8", "::/0"}, match[0].(map[string]any)["remote_ip"].(map[string]any)["ranges"])

	local := s["tcp-25565"].(map[string]any)["routes"].([]any)[0].(map[string]any)
	assert.NotContains(t, local, "match", "a local port is controlled by binding loopback, not a matcher")
}

func TestRenderConfig_RefusesAPublicPortWithoutAnAllowlist(t *testing.T) {
	_, err := RenderConfig("my-app", []appports.Port{{Protocol: "tcp", HostPort: 1000, ContainerPort: 1, Access: "public"}}, nil)
	require.Error(t, err, "rendering must never turn a missing allowlist into an open listener")
}

func TestBindings_LocalIsLoopbackPublicIsEveryInterface(t *testing.T) {
	assert.ElementsMatch(t, []runtime.PortBinding{
		{HostIP: "127.0.0.1", HostPort: 25565, ContainerPort: 25565, Protocol: "tcp"},
		{HostIP: "", HostPort: 51820, ContainerPort: 51820, Protocol: "udp"},
	}, Bindings(samplePorts()))
}

func TestContainerConfig_Hardening_And_NoApplicationIDLabel(t *testing.T) {
	cfg, hash, err := ContainerConfig("my-app-ports", "sha256:abc", "belune-proj", "11111111-1111-4111-8111-111111111111", "my-app", nil, samplePorts())
	require.NoError(t, err)
	assert.Equal(t, "sha256:abc", cfg.Image)
	assert.Equal(t, []string{"ALL"}, cfg.CapDrop)
	assert.Equal(t, []string{"NET_BIND_SERVICE"}, cfg.CapAdd)
	assert.Contains(t, cfg.SecurityOpt, "no-new-privileges")
	assert.True(t, cfg.ReadonlyRootfs)
	assert.Contains(t, cfg.Tmpfs, "/config", "Caddy autosaves its config there")
	assert.EqualValues(t, 64<<20, cfg.MemoryLimit)
	assert.NotContains(t, cfg.Labels, runtime.LabelApplicationID)
	assert.Equal(t, hash, cfg.Labels[runtime.LabelPortProxyConfig])
	assert.True(t, strings.HasPrefix(cfg.Entrypoint[2], `printf %s "$BELUNE_L4_CONFIG"`))
	assert.NotNil(t, cfg.Cmd, "an empty non-nil Cmd, so the image's own CMD never rides along")
}

func TestConfigHash_ChangesWithAnythingThatMakesTheProxyStale(t *testing.T) {
	base := func(ports []appports.Port, image string) string {
		_, h, err := ContainerConfig("n", image, "net", "id", "my-app", nil, ports)
		require.NoError(t, err)
		return h
	}
	ref := base(samplePorts(), "sha256:a")
	assert.Equal(t, ref, base(samplePorts(), "sha256:a"), "deterministic")
	assert.NotEqual(t, ref, base(samplePorts(), "sha256:b"), "a new Caddy image")

	changed := samplePorts()
	changed[1].AllowCIDRs = []string{"10.0.0.0/8"}
	assert.NotEqual(t, ref, base(changed, "sha256:a"), "an allowlist change")

	moved := samplePorts()
	moved[0].Access = "public"
	moved[0].AllowCIDRs = []string{"::/0", "10.0.0.0/8"}
	assert.NotEqual(t, ref, base(moved, "sha256:a"), "local to public")
}

func TestContainerName_RespectsDockersLimit(t *testing.T) {
	n, err := ContainerName("my-app")
	require.NoError(t, err)
	assert.Equal(t, "my-app-ports", n)
	_, err = ContainerName(strings.Repeat("a", 251))
	require.Error(t, err)
}

func TestDescribe(t *testing.T) {
	assert.Equal(t, State{State: StateNone}, Describe(nil))
	assert.Equal(t, State{State: StateRunning}, Describe(&runtime.ContainerState{Status: "running"}))
	assert.Equal(t, State{State: StateStarting}, Describe(&runtime.ContainerState{Status: "created"}))
	assert.Equal(t, StateRestarting, Describe(&runtime.ContainerState{Status: "restarting"}).State)

	failed := Describe(&runtime.ContainerState{Status: "created", Error: "port is already allocated"})
	assert.Equal(t, State{State: StateFailed, Error: "port is already allocated"}, failed, "Docker's own words")
	assert.Equal(t, "exited with code 2", Describe(&runtime.ContainerState{Status: "exited", ExitCode: 2}).Error)
}

// ⛔ Docker's userland proxy forwards a loopback client, or an IPv6 client reaching an
// IPv4 container, FROM the network gateway. An allowlist narrower than "everyone" that
// contains the gateway would admit them without naming them.
func TestRenderConfig_RestrictedAllowlistsGuardAgainstTheGateway(t *testing.T) {
	ports := []appports.Port{
		{Protocol: "tcp", HostPort: 1000, ContainerPort: 1, Access: "public", AllowCIDRs: []string{"172.16.0.0/12", "10.0.0.0/8"}},
		{Protocol: "tcp", HostPort: 1001, ContainerPort: 1, Access: "public", AllowCIDRs: []string{"0.0.0.0/0", "::/0"}},
	}
	b, err := RenderConfig("my-app", ports, []string{"172.20.0.1"})
	require.NoError(t, err)
	var cfg map[string]any
	require.NoError(t, json.Unmarshal(b, &cfg))
	s := servers(cfg)

	restricted := s["tcp-1000"].(map[string]any)["routes"].([]any)[0].(map[string]any)["match"].([]any)[0].(map[string]any)
	assert.Equal(t, []any{"172.16.0.0/12", "10.0.0.0/8"}, restricted["remote_ip"].(map[string]any)["ranges"])
	not := restricted["not"].([]any)[0].(map[string]any)["remote_ip"].(map[string]any)["ranges"]
	assert.Equal(t, []any{"172.20.0.1/32"}, not, "the gateway is excluded from a restricted allowlist")

	everyone := s["tcp-1001"].(map[string]any)["routes"].([]any)[0].(map[string]any)["match"].([]any)[0].(map[string]any)
	assert.NotContains(t, everyone, "not", "an explicit allow-everyone names the gateway's clients too")
}

func TestGateways(t *testing.T) {
	rt := &gwRuntime{nets: []runtime.NetworkInfo{{Name: "a", Gateways: []string{"10.1.0.1"}}, {Name: "belune-p", Gateways: []string{"172.20.0.1"}}, {Name: "nogw"}}}
	got, err := Gateways(context.Background(), rt, "belune-p")
	require.NoError(t, err)
	assert.Equal(t, []string{"172.20.0.1"}, got)
	_, err = Gateways(context.Background(), rt, "nogw")
	require.Error(t, err, "no gateway means no trustworthy allowlist: an error, never an empty list")
	_, err = Gateways(context.Background(), rt, "missing")
	require.Error(t, err)
}

// gwRuntime answers ListNetworks only; the embedded nil interface panics on anything else.
type gwRuntime struct {
	runtime.ContainerRuntime
	nets []runtime.NetworkInfo
}

func (g *gwRuntime) ListNetworks(context.Context) ([]runtime.NetworkInfo, error) { return g.nets, nil }
