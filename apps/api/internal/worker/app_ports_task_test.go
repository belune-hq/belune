package worker_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/belune-hq/belune/internal/appports"
	"github.com/belune-hq/belune/internal/naming"
	"github.com/belune-hq/belune/internal/portproxy"
	"github.com/belune-hq/belune/internal/proxy/capability"
	"github.com/belune-hq/belune/internal/runtime"
	"github.com/belune-hq/belune/internal/store/generated"
	"github.com/belune-hq/belune/internal/testutil"
)

const caddyImage = "sha256:1111111111111111111111111111111111111111111111111111111111111111"

// newPortsRig seeds an application with two ports and a runtime that has a Caddy to take
// its image from.
func newPortsRig(t *testing.T) (*testutil.MockContainerRuntime, generated.Application, func() error, string, []appports.Port) {
	t.Helper()
	ctx := context.Background()
	require.NoError(t, testutil.TruncateAll(ctx, testPool))
	t.Cleanup(func() { _ = testutil.TruncateAll(ctx, testPool) })
	app, _ := seedApp(t)

	rt := &testutil.MockContainerRuntime{
		ListSystemContainers_: []runtime.ContainerInfo{{ID: "caddy-id", Name: "belune-caddy", Labels: map[string]string{"belune-system": "caddy"}}},
		StorageByName:         map[string]runtime.ContainerStorage{"caddy-id": {Image: caddyImage}},
	}
	// The project network the proxy joins, with the gateway its allowlists must guard against.
	rt.ListNetworks_ = []runtime.NetworkInfo{{Name: naming.ProjectNetworkName(projectSlugOf(t, app)), Gateways: []string{"172.20.0.1"}}}
	h := newTestHandler(rt, nil)
	caps := &testutil.MockCapabilities{}
	caps.Set(capability.NewSet(capability.ModuleLayer4))
	h.Capabilities = caps

	ports := []appports.Port{
		{Protocol: "tcp", HostPort: 25565, ContainerPort: 25565, Access: "local", AllowCIDRs: []string{}},
		{Protocol: "udp", HostPort: 51820, ContainerPort: 51820, Access: "public", AllowCIDRs: []string{"10.0.0.0/8"}},
	}
	for _, p := range ports {
		_, err := testQueries.InsertApplicationPort(ctx, generated.InsertApplicationPortParams{
			ApplicationID: app.ID, Protocol: p.Protocol, HostPort: int32(p.HostPort),
			ContainerPort: int32(p.ContainerPort), Access: p.Access, AllowCidrs: p.AllowCIDRs,
		})
		require.NoError(t, err)
	}
	name, err := portproxy.ContainerName(app.Slug)
	require.NoError(t, err)
	return rt, app, func() error { return h.ReconcileAppPorts(ctx, app.ID) }, name, ports
}

func wantHash(t *testing.T, app generated.Application, projectSlug, name, image string, ports []appports.Port) string {
	t.Helper()
	_, hash, err := portproxy.ContainerConfig(name, image, naming.ProjectNetworkName(projectSlug), uuidString(app.ID), app.Slug, []string{"172.20.0.1"}, ports)
	require.NoError(t, err)
	return hash
}

func TestReconcileAppPorts_CreatesTheProxyFromTheCaddyImage(t *testing.T) {
	rt, app, reconcile, name, _ := newPortsRig(t)
	require.NoError(t, reconcile())

	require.Len(t, rt.CreateCalls, 1)
	cfg := rt.CreateCalls[0]
	assert.Equal(t, name, cfg.Name)
	assert.Equal(t, caddyImage, cfg.Image, "the image is the running Caddy's, by id: no pull")
	assert.Equal(t, naming.ProjectNetworkName(projectSlugOf(t, app)), cfg.Network)
	assert.Equal(t, []string{"ALL"}, cfg.CapDrop)
	assert.Equal(t, []string{"NET_BIND_SERVICE"}, cfg.CapAdd, "the only capability given back; the caddy binary needs it to exec")
	assert.True(t, cfg.ReadonlyRootfs)
	assert.ElementsMatch(t, []runtime.PortBinding{
		{HostIP: "127.0.0.1", HostPort: 25565, ContainerPort: 25565, Protocol: "tcp"},
		{HostIP: "", HostPort: 51820, ContainerPort: 51820, Protocol: "udp"},
	}, cfg.PortBindings, "local binds loopback only; public binds every interface")
	assert.Contains(t, cfg.Env["BELUNE_L4_CONFIG"], app.Slug+":25565", "it forwards to the app's stable alias")
	assert.Contains(t, cfg.Env["BELUNE_L4_CONFIG"], "172.20.0.1/32", "a restricted public allowlist excludes the network gateway")
	assert.Equal(t, []string{name}, rt.StartCalls)
	assert.Empty(t, rt.PullCalls, "the image is already on the host")
}

// ⛔ A proxy carrying application-id would be read as an instance of the application by
// the event watcher, log collector, metrics and the deploy path.
func TestReconcileAppPorts_TheProxyCarriesNoApplicationIDLabel(t *testing.T) {
	rt, app, reconcile, _, _ := newPortsRig(t)
	require.NoError(t, reconcile())
	require.Len(t, rt.CreateCalls, 1)
	labels := rt.CreateCalls[0].Labels
	assert.NotContains(t, labels, runtime.LabelApplicationID)
	assert.NotContains(t, labels, runtime.LabelDatabaseID)
	assert.NotContains(t, labels, runtime.LabelProcessType)
	assert.Equal(t, uuidString(app.ID), labels[runtime.LabelPortProxyFor])
	assert.NotEmpty(t, labels[runtime.LabelPortProxyConfig])
}

func TestReconcileAppPorts_ACurrentRunningProxyIsLeftAlone(t *testing.T) {
	rt, app, reconcile, name, ports := newPortsRig(t)
	rt.InspectStates = map[string]*runtime.ContainerState{name: {
		Status: "running",
		Labels: map[string]string{runtime.LabelPortProxyConfig: wantHash(t, app, projectSlugOf(t, app), name, caddyImage, ports)},
	}}
	require.NoError(t, reconcile())
	assert.Empty(t, rt.CreateCalls)
	assert.Empty(t, rt.RemoveCalls, "a converged proxy is not recreated: that would drop its ports")
	assert.Empty(t, rt.StartCalls)
}

func TestReconcileAppPorts_ANewCaddyImageRecreatesTheProxy(t *testing.T) {
	rt, app, reconcile, name, ports := newPortsRig(t)
	rt.InspectStates = map[string]*runtime.ContainerState{name: {
		Status: "running",
		Labels: map[string]string{runtime.LabelPortProxyConfig: wantHash(t, app, projectSlugOf(t, app), name, "sha256:old", ports)},
	}}
	require.NoError(t, reconcile())
	assert.Equal(t, []string{name}, rt.RemoveCalls)
	require.Len(t, rt.CreateCalls, 1)
	assert.Equal(t, caddyImage, rt.CreateCalls[0].Image)
}

func TestReconcileAppPorts_ChangedPortsRecreateTheProxy(t *testing.T) {
	rt, _, reconcile, name, _ := newPortsRig(t)
	rt.InspectStates = map[string]*runtime.ContainerState{name: {
		Status: "running", Labels: map[string]string{runtime.LabelPortProxyConfig: "from-an-earlier-list"},
	}}
	require.NoError(t, reconcile())
	assert.Equal(t, []string{name}, rt.RemoveCalls)
	assert.Len(t, rt.CreateCalls, 1)
}

func TestReconcileAppPorts_ACurrentButStoppedProxyIsStartedNotRecreated(t *testing.T) {
	rt, app, reconcile, name, ports := newPortsRig(t)
	rt.InspectStates = map[string]*runtime.ContainerState{name: {
		Status: "created", Error: "port is already allocated",
		Labels: map[string]string{runtime.LabelPortProxyConfig: wantHash(t, app, projectSlugOf(t, app), name, caddyImage, ports)},
	}}
	require.NoError(t, reconcile())
	assert.Empty(t, rt.CreateCalls)
	assert.Empty(t, rt.RemoveCalls)
	assert.Equal(t, []string{name}, rt.StartCalls, "the sweep retries a start that failed because a port was taken")
}

func TestReconcileAppPorts_AFailedStartKeepsTheContainerForItsError(t *testing.T) {
	rt, _, reconcile, name, _ := newPortsRig(t)
	rt.StartErr = assert.AnError
	require.NoError(t, reconcile(), "the container exists and carries Docker's error; failing the task would just retry")
	assert.Len(t, rt.CreateCalls, 1)
	assert.NotContains(t, rt.RemoveCalls, name)
}

func TestReconcileAppPorts_NoRowsRemovesTheProxy(t *testing.T) {
	rt, app, reconcile, name, _ := newPortsRig(t)
	require.NoError(t, testQueries.DeleteApplicationPorts(context.Background(), app.ID))
	rt.InspectStates = map[string]*runtime.ContainerState{name: {Status: "running"}}
	require.NoError(t, reconcile())
	assert.Equal(t, []string{name}, rt.RemoveCalls)
	assert.Empty(t, rt.CreateCalls)
}

func TestReconcileAppPorts_NoRowsAndNoProxyDoesNothing(t *testing.T) {
	rt, app, reconcile, _, _ := newPortsRig(t)
	require.NoError(t, testQueries.DeleteApplicationPorts(context.Background(), app.ID))
	require.NoError(t, reconcile())
	assert.Empty(t, rt.RemoveCalls)
	assert.Empty(t, rt.CreateCalls)
}

func TestReconcileAppPorts_CaddyWithoutLayer4CreatesNothingAndLeavesTheProxy(t *testing.T) {
	ctx := context.Background()
	rt, app, _, name, _ := newPortsRig(t)
	h := newTestHandler(rt, nil)
	caps := &testutil.MockCapabilities{}
	caps.Set(capability.NewSet("http.handlers.reverse_proxy"))
	h.Capabilities = caps

	require.NoError(t, h.ReconcileAppPorts(ctx, app.ID))
	assert.Empty(t, rt.CreateCalls)

	rt.InspectStates = map[string]*runtime.ContainerState{name: {Status: "running", Labels: map[string]string{runtime.LabelPortProxyConfig: "stale"}}}
	require.NoError(t, h.ReconcileAppPorts(ctx, app.ID))
	assert.Empty(t, rt.RemoveCalls, "an existing proxy is left alone when the capability disappears")
	assert.Empty(t, rt.CreateCalls)
}

func TestReconcileAppPorts_NoCaddyContainerIsAnErrorSoItRetries(t *testing.T) {
	rt, _, reconcile, _, _ := newPortsRig(t)
	rt.ListSystemContainers_ = nil
	require.Error(t, reconcile())
	assert.Empty(t, rt.CreateCalls)
}

func TestAppPortsSweep_ReconcilesEveryApplicationWithPorts(t *testing.T) {
	rt, _, _, name, _ := newPortsRig(t)
	h := newTestHandler(rt, nil)
	caps := &testutil.MockCapabilities{}
	caps.Set(capability.NewSet(capability.ModuleLayer4))
	h.Capabilities = caps
	h.HandleAppPortsSweep(context.Background())
	require.Len(t, rt.CreateCalls, 1)
	assert.Equal(t, name, rt.CreateCalls[0].Name)
}

// The orphan sweep deletes anything managed-by=belune that nothing claims. The proxy
// carries port-proxy-for, not application-id, so without its own claim it would be
// removed an hour after it started.
func TestCleanupOrphanContainers_ASweepSparesAPortProxyWhoseApplicationExists(t *testing.T) {
	rt := &testutil.MockContainerRuntime{}
	h := newTestHandler(rt, nil)
	app, _ := seedApp(t)
	old := time.Now().Add(-24 * time.Hour)

	rt.ListContainers_ = []runtime.ContainerInfo{
		{Name: app.Slug + "-ports", CreatedAt: old, Labels: map[string]string{runtime.LabelPortProxyFor: uuidString(app.ID)}},
		{Name: "gone-ports", CreatedAt: old, Labels: map[string]string{runtime.LabelPortProxyFor: "6f1c2f6e-0000-4000-8000-000000000000"}},
	}
	runFullCleanup(t, h)

	assert.NotContains(t, rt.RemoveCalls, app.Slug+"-ports", "a live application's port proxy survives the sweep")
	assert.NotContains(t, rt.StopCalls, app.Slug+"-ports")
	assert.Contains(t, rt.RemoveCalls, "gone-ports", "a proxy whose application is gone is still reaped")
}

// No gateway means no trustworthy allowlist: the proxy is not built, and the task retries.
func TestReconcileAppPorts_NoGatewayIsAnErrorNotAnUnguardedProxy(t *testing.T) {
	rt, _, reconcile, _, _ := newPortsRig(t)
	rt.ListNetworks_ = nil
	require.Error(t, reconcile())
	assert.Empty(t, rt.CreateCalls)
}
