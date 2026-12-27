package testutil

import (
	"context"
	"io"
	"strings"
	"sync"
	"time"

	"github.com/hibiken/asynq"

	"github.com/belune-hq/belune/internal/logtailer"
	"github.com/belune-hq/belune/internal/proxy"
	"github.com/belune-hq/belune/internal/proxy/capability"
	"github.com/belune-hq/belune/internal/runtime"
	"github.com/belune-hq/belune/internal/waf"
)

// MockContainerRuntime implements runtime.ContainerRuntime for testing.
type MockContainerRuntime struct {
	RemoveVolumeCalls     []string
	CreateDataVolumeCalls []string
	VolumeListCalls       int
	PruneVolumeCalls      [][]string
	mu                    sync.Mutex
	StopCalls             []string
	RemoveCalls           []string
	RestartCalls          []string
	RestartErr            error
	StartCalls            []string
	// StartCtxErrs records ctx.Err() at each StartContainer, like RemoveCtxErrs.
	StartCtxErrs []error
	StartErr     error // when set, StartContainer returns it
	StopErr      error // when set, StopContainer returns it
	// StopFunc, when set, runs inside StopContainer (outside the lock): lets a test
	// make a stop slow, or cancel a caller's context part-way through it.
	StopFunc func(ctx context.Context, id string) error
	// RemoveCtxErrs records ctx.Err() at each RemoveContainer call, so a test can
	// tell a removal made with a live context from one made with a dead one.
	RemoveCtxErrs []error
	// RemoveFunc, when set, backs RemoveContainer (called outside the lock): lets a test fail the
	// removal of one named container, or block it.
	RemoveFunc  func(ctx context.Context, id string) error
	CreateCalls []runtime.ContainerConfig
	// CreateFunc, when set, backs CreateContainer: lets a test return a distinct id
	// per container, or fail one by name. Nil keeps the single fixed id.
	CreateFunc        func(cfg runtime.ContainerConfig) (string, error)
	PullCalls         []string        // image tags passed to PullImage
	HealthStatus_     string          // returned by ContainerHealth (empty → "healthy")
	HealthCalls       []string        // container names ContainerHealth was asked about
	ImageMissing_     bool            // when true, ImageExists reports false
	ContainerMissing_ bool            // when true, ContainerExists reports false
	MissingNames      map[string]bool // ContainerExists reports false for these names only
	ListContainers_   []runtime.ContainerInfo
	// LogsRequested records the container names ContainerLogs was asked for, and
	// ContainerLogsBody_ (by name) is what it returns, so a test can tell WHICH
	// container a stream was attached to.
	ExecTTYRequested   []string // container names ContainerExecTTY was asked for
	LogsRequested      []string
	ContainerLogsBody_ map[string]string
	// StatsFunc, when set, backs ContainerStats (called outside the lock so a
	// test can prove concurrent callers overlap). Nil → zeroed stats.
	StatsFunc func(ctx context.Context, name string) (*runtime.ContainerResourceStats, error)

	// Read-only admin Docker inspect fixtures (nil → empty result).
	ListAllContainers_    []runtime.ContainerInfo
	ContainerLogsTail_    string
	ListSystemContainers_ []runtime.ContainerInfo
	// ListContainersErr, when set, fails every container listing (ListContainers,
	// ListAllContainers, ListSystemContainers) — the runtime being unreachable, as
	// distinct from the container simply not existing.
	ListContainersErr  error
	ListImages_        []runtime.ImageInfo
	ListVolumes_       []runtime.VolumeInfo
	ListNetworks_      []runtime.NetworkInfo
	NetworkAttachCalls []string
	ConnectNetworkErr  error
	SetAliasCalls      []string
	AliasHolders       map[string][]string
	// DaemonAPIVersion_ is what DaemonAPIVersion reports; empty means current.
	DaemonAPIVersion_ string
	// InspectVolumeErr, when set, fails every InspectVolume.
	InspectVolumeErr   error
	InspectVolumeCalls []string
	SystemInfo_        *runtime.DockerSystemInfo
	SystemDiskUsage_   *runtime.DockerDiskUsage

	// ResolveImageDigest_ is returned by ResolveImageDigest; ResolveDigestCalls
	// records the refs it was asked to resolve.
	ResolveImageDigest_ string
	ResolveDigestCalls  []string

	// ExecFunc, when set, backs ContainerExec — lets tests simulate dump output
	// and exit codes. When nil, ContainerExec is a no-op returning exit 0.
	ExecFunc func(ctx context.Context, container string, cmd []string, stdin io.Reader, stdout, stderr io.Writer) (int, error)
	// RunHelperFunc, when set, backs RunHelper (volume tar snapshot/restore).
	// When nil, RunHelper is a no-op returning exit 0.
	RunHelperFunc func(ctx context.Context, cfg runtime.ContainerConfig, stdin io.Reader, stdout, stderr io.Writer) (int, error)
	// SpawnUpdateHelperCalls records every SpawnUpdateHelper invocation, so a
	// test can assert an update was (or was not) triggered without a real
	// container ever starting.
	SpawnUpdateHelperCalls []runtime.UpdateHelperConfig
	// PullErr, when set, is returned by PullImage after recording the call.
	PullErr   error
	PullAuths []*runtime.RegistryAuth
	// PullFunc, when set, runs inside PullImage (outside the mock's lock) and
	// its error is returned — lets a test block a pull to prove it does not
	// depend on the caller's context.
	PullFunc func(ctx context.Context, image string) error
	// StorageByName is what ContainerStorage returns per container name; InspectStates
	// and InspectErr back InspectContainerState.
	StorageByName map[string]runtime.ContainerStorage
	InspectStates map[string]*runtime.ContainerState
	InspectErr    error
	// SpawnUpdateHelperErr, when set, is returned by SpawnUpdateHelper instead
	// of a fake container id.
	SpawnUpdateHelperErr error
	// WaitFunc, when set, backs WaitContainer (outside the lock): a test returns an
	// exit code, blocks until ctx ends to simulate a job that never finishes, or
	// fails. Nil reports exit 0 at once. WaitCalls records the ids it was asked about.
	WaitFunc  func(ctx context.Context, id string) (int, error)
	WaitCalls []string
}

func (m *MockContainerRuntime) WaitContainer(ctx context.Context, id string) (int, error) {
	m.mu.Lock()
	m.WaitCalls = append(m.WaitCalls, id)
	fn := m.WaitFunc
	m.mu.Unlock()
	if fn != nil {
		return fn(ctx, id)
	}
	return 0, nil
}

func (m *MockContainerRuntime) CreateContainer(_ context.Context, cfg runtime.ContainerConfig) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.CreateCalls = append(m.CreateCalls, cfg)
	if m.CreateFunc != nil {
		return m.CreateFunc(cfg)
	}
	return "mock-container-id", nil
}

func (m *MockContainerRuntime) StartContainer(ctx context.Context, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.StartCalls = append(m.StartCalls, id)
	m.StartCtxErrs = append(m.StartCtxErrs, ctx.Err())
	return m.StartErr
}

func (m *MockContainerRuntime) StopContainer(ctx context.Context, id string) error {
	m.mu.Lock()
	m.StopCalls = append(m.StopCalls, id)
	fn, stopErr := m.StopFunc, m.StopErr
	m.mu.Unlock()
	if fn != nil {
		return fn(ctx, id)
	}
	return stopErr
}

func (m *MockContainerRuntime) RemoveContainer(ctx context.Context, id string) error {
	m.mu.Lock()
	m.RemoveCalls = append(m.RemoveCalls, id)
	m.RemoveCtxErrs = append(m.RemoveCtxErrs, ctx.Err())
	fn := m.RemoveFunc
	m.mu.Unlock()
	if fn != nil {
		return fn(ctx, id)
	}
	return nil
}

func (m *MockContainerRuntime) RestartContainer(_ context.Context, id string, _ int) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.RestartCalls = append(m.RestartCalls, id)
	return m.RestartErr
}

func (m *MockContainerRuntime) UpdateContainerResources(_ context.Context, _ string, _ float64, _ int64) error {
	return nil
}

func (m *MockContainerRuntime) ContainerLogs(_ context.Context, name string, _ bool) (io.ReadCloser, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.LogsRequested = append(m.LogsRequested, name)
	return io.NopCloser(strings.NewReader(m.ContainerLogsBody_[name])), nil
}

func (m *MockContainerRuntime) ContainerLogsSince(_ context.Context, _ string, _ time.Time) (io.ReadCloser, error) {
	return io.NopCloser(strings.NewReader("")), nil
}

// ContainerLogsTail_ is the canned tail returned by ContainerLogsTail. Empty
// keeps the previous behaviour (no output); the update-status handler quotes
// this to explain WHY an update helper failed, so a test asserting that message
// needs to seed it.
func (m *MockContainerRuntime) ContainerLogsTail(_ context.Context, _ string, _ int) (io.ReadCloser, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return io.NopCloser(strings.NewReader(m.ContainerLogsTail_)), nil
}

func (m *MockContainerRuntime) ListContainers(_ context.Context) ([]runtime.ContainerInfo, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.ListContainersErr != nil {
		return nil, m.ListContainersErr
	}
	if m.ListContainers_ == nil {
		return []runtime.ContainerInfo{}, nil
	}
	return m.ListContainers_, nil
}

func (m *MockContainerRuntime) ListAllContainers(_ context.Context) ([]runtime.ContainerInfo, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.ListContainersErr != nil {
		return nil, m.ListContainersErr
	}
	if m.ListAllContainers_ == nil {
		return []runtime.ContainerInfo{}, nil
	}
	return m.ListAllContainers_, nil
}

func (m *MockContainerRuntime) ListSystemContainers(_ context.Context) ([]runtime.ContainerInfo, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.ListContainersErr != nil {
		return nil, m.ListContainersErr
	}
	return m.ListSystemContainers_, nil
}

func (m *MockContainerRuntime) ListImages(_ context.Context) ([]runtime.ImageInfo, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.ListImages_ == nil {
		return []runtime.ImageInfo{}, nil
	}
	return m.ListImages_, nil
}

func (m *MockContainerRuntime) ListVolumes(_ context.Context) ([]runtime.VolumeInfo, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.VolumeListCalls++
	if m.ListVolumes_ == nil {
		return []runtime.VolumeInfo{}, nil
	}
	return m.ListVolumes_, nil
}

// DaemonAPIVersion reports DaemonAPIVersion_, or a current daemon.
func (m *MockContainerRuntime) DaemonAPIVersion(_ context.Context) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.DaemonAPIVersion_ == "" {
		return "1.51", nil
	}
	return m.DaemonAPIVersion_, nil
}

// InspectVolume answers from ListVolumes_, so one fixture drives both.
func (m *MockContainerRuntime) InspectVolume(_ context.Context, name string) (*runtime.VolumeInfo, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.InspectVolumeCalls = append(m.InspectVolumeCalls, name)
	if m.InspectVolumeErr != nil {
		return nil, m.InspectVolumeErr
	}
	for _, v := range m.ListVolumes_ {
		if v.Name == name {
			return &v, nil
		}
	}
	return nil, nil
}

func (m *MockContainerRuntime) ListNetworks(_ context.Context) ([]runtime.NetworkInfo, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.ListNetworks_ == nil {
		return []runtime.NetworkInfo{}, nil
	}
	return m.ListNetworks_, nil
}

func (m *MockContainerRuntime) SystemInfo(_ context.Context) (*runtime.DockerSystemInfo, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.SystemInfo_ == nil {
		return &runtime.DockerSystemInfo{}, nil
	}
	return m.SystemInfo_, nil
}

func (m *MockContainerRuntime) SystemDiskUsage(_ context.Context) (*runtime.DockerDiskUsage, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.SystemDiskUsage_ == nil {
		return &runtime.DockerDiskUsage{}, nil
	}
	return m.SystemDiskUsage_, nil
}

func (m *MockContainerRuntime) ResolveImageDigest(_ context.Context, ref string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ResolveDigestCalls = append(m.ResolveDigestCalls, ref)
	return m.ResolveImageDigest_, nil
}

func (m *MockContainerRuntime) PullImage(ctx context.Context, image string, auth *runtime.RegistryAuth) error {
	m.mu.Lock()
	m.PullCalls = append(m.PullCalls, image)
	m.PullAuths = append(m.PullAuths, auth)
	fn, err := m.PullFunc, m.PullErr
	m.mu.Unlock()
	if fn != nil {
		return fn(ctx, image)
	}
	return err
}
func (m *MockContainerRuntime) BuildImage(_ context.Context, _, _, _ string, _ io.Writer) error {
	return nil
}
func (m *MockContainerRuntime) LoadImage(_ context.Context, tarball io.Reader, _ string, _ io.Writer) error {
	// Drain like the daemon would: the producer writes through a pipe.
	_, err := io.Copy(io.Discard, tarball)
	return err
}
func (m *MockContainerRuntime) CreateNetwork(_ context.Context, _ string) error { return nil }
func (m *MockContainerRuntime) RemoveNetwork(_ context.Context, _ string) error { return nil }
func (m *MockContainerRuntime) ConnectContainerToNetwork(_ context.Context, container, network string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.NetworkAttachCalls = append(m.NetworkAttachCalls, container+" "+network)
	return m.ConnectNetworkErr
}

// SetNetworkAliases records the call.
func (m *MockContainerRuntime) SetNetworkAliases(_ context.Context, container, network string, aliases []string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.SetAliasCalls = append(m.SetAliasCalls, container+" "+network+" "+strings.Join(aliases, ","))
	return nil
}

// NetworkAliasHolders reports AliasHolders for the alias.
func (m *MockContainerRuntime) NetworkAliasHolders(_ context.Context, _, alias string) ([]string, error) {
	return m.AliasHolders[alias], nil
}
func (m *MockContainerRuntime) CreateVolume(_ context.Context, _ string) error      { return nil }
func (m *MockContainerRuntime) CreateCacheVolume(_ context.Context, _ string) error { return nil }
func (m *MockContainerRuntime) CreateDataVolume(_ context.Context, name string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.CreateDataVolumeCalls = append(m.CreateDataVolumeCalls, name)
	return nil
}
func (m *MockContainerRuntime) VolumeSize(_ context.Context, _ string) (int64, error) {
	return 0, nil
}
func (m *MockContainerRuntime) VolumeSizes(_ context.Context, _ []string) (map[string]int64, error) {
	return map[string]int64{}, nil
}
func (m *MockContainerRuntime) RemoveVolume(_ context.Context, name string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.RemoveVolumeCalls = append(m.RemoveVolumeCalls, name)
	return nil
}
func (m *MockContainerRuntime) RemoveImage(_ context.Context, _ string) error { return nil }
func (m *MockContainerRuntime) PruneImages(_ context.Context) error           { return nil }
func (m *MockContainerRuntime) PruneVolumes(_ context.Context, keep []string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.PruneVolumeCalls = append(m.PruneVolumeCalls, append([]string(nil), keep...))
	return nil
}
func (m *MockContainerRuntime) PruneBuildCache(_ context.Context) error { return nil }
func (m *MockContainerRuntime) ContainerStats(ctx context.Context, name string) (*runtime.ContainerResourceStats, error) {
	if m.StatsFunc != nil {
		return m.StatsFunc(ctx, name)
	}
	return &runtime.ContainerResourceStats{}, nil
}

// ImageExists returns ImageMissing_ inverted: it reports true (present) by
// default so existing tests are unaffected; set ImageMissing_ to simulate a
// deleted image.
func (m *MockContainerRuntime) ImageExists(_ context.Context, _ string) (bool, error) {
	return !m.ImageMissing_, nil
}

// ContainerExists returns ContainerMissing_ inverted: it reports true (present)
// by default so existing tests are unaffected; set ContainerMissing_ to simulate
// a deleted container.
func (m *MockContainerRuntime) ContainerExists(_ context.Context, name string) (bool, error) {
	if m.MissingNames[name] {
		return false, nil
	}
	return !m.ContainerMissing_, nil
}

// ContainerHealth returns HealthStatus_, defaulting to "healthy" so the deploy
// gate passes in tests that do not exercise it. Set HealthStatus_ to drive it.
func (m *MockContainerRuntime) ContainerHealth(_ context.Context, name string) (string, error) {
	m.mu.Lock()
	m.HealthCalls = append(m.HealthCalls, name)
	m.mu.Unlock()
	if m.HealthStatus_ == "" {
		return "healthy", nil
	}
	return m.HealthStatus_, nil
}

func (m *MockContainerRuntime) ContainerEvents(_ context.Context, _ map[string][]string) (<-chan runtime.ContainerEvent, <-chan error) {
	ch := make(chan runtime.ContainerEvent)
	errCh := make(chan error)
	close(ch)
	close(errCh)
	return ch, errCh
}

// ContainerExecTTY records which container a shell was opened in and returns a
// no-op session, so a handler test can tell WHICH container was targeted.
func (m *MockContainerRuntime) ContainerExecTTY(_ context.Context, name string, _ []string) (*runtime.TerminalExecSession, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ExecTTYRequested = append(m.ExecTTYRequested, name)
	return &runtime.TerminalExecSession{ExecID: "mock-exec-" + name, RWC: nopRWC{}}, nil
}

func (m *MockContainerRuntime) HostShellSession(_ context.Context, _ string) (*runtime.TerminalExecSession, error) {
	return &runtime.TerminalExecSession{ExecID: "mock-host-exec", RWC: nopRWC{}}, nil
}

func (m *MockContainerRuntime) ContainerExecResize(_ context.Context, _ string, _, _ uint) error {
	return nil
}

// nopRWC is a no-op ReadWriteCloser for terminal-session mocks.
type nopRWC struct{}

func (nopRWC) Read([]byte) (int, error)    { return 0, io.EOF }
func (nopRWC) Write(p []byte) (int, error) { return len(p), nil }
func (nopRWC) Close() error                { return nil }

func (m *MockContainerRuntime) ContainerExec(ctx context.Context, container string, cmd []string, stdin io.Reader, stdout, stderr io.Writer) (int, error) {
	if m.ExecFunc != nil {
		return m.ExecFunc(ctx, container, cmd, stdin, stdout, stderr)
	}
	return 0, nil
}

func (m *MockContainerRuntime) RunHelper(ctx context.Context, cfg runtime.ContainerConfig, stdin io.Reader, stdout, stderr io.Writer) (int, error) {
	if m.RunHelperFunc != nil {
		return m.RunHelperFunc(ctx, cfg, stdin, stdout, stderr)
	}
	return 0, nil
}

func (m *MockContainerRuntime) SpawnUpdateHelper(_ context.Context, cfg runtime.UpdateHelperConfig) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.SpawnUpdateHelperCalls = append(m.SpawnUpdateHelperCalls, cfg)
	if m.SpawnUpdateHelperErr != nil {
		return "", m.SpawnUpdateHelperErr
	}
	return "mock-update-helper-id", nil
}

// MockProxyManager implements proxy.ProxyManager for testing.
type MockProxyManager struct {
	mu            sync.Mutex
	AddedRoutes   []proxy.RouteConfig
	RemovedRoutes []string
	// AddRouteErr, when set, makes AddRoute fail (after recording nothing).
	AddRouteErr error
	// DNSPolicies is the last set SyncDNSPolicies received.
	DNSPolicies []proxy.DNSPolicy
	// WAFSyncs is every config SyncWAF received, in order.
	WAFSyncs []proxy.WAFConfig
	// CrowdSecSyncs is every config SyncCrowdSec received, in order.
	CrowdSecSyncs []proxy.CrowdSecConfig
	// TrustedProxySyncs is every config SyncTrustedProxies received, in order.
	TrustedProxySyncs []proxy.TrustedProxiesConfig
}

func (m *MockProxyManager) AddRoute(_ context.Context, cfg proxy.RouteConfig) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.AddRouteErr != nil {
		return m.AddRouteErr
	}
	m.AddedRoutes = append(m.AddedRoutes, cfg)
	return nil
}

func (m *MockProxyManager) RemoveRoute(_ context.Context, hostname, _ string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.RemovedRoutes = append(m.RemovedRoutes, hostname)
	return nil
}

func (m *MockProxyManager) SetupTLS(_ context.Context, _, _, _, _ string) error { return nil }

func (m *MockProxyManager) SyncAutoHTTPS(_ context.Context, _, _ []string) error { return nil }

func (m *MockProxyManager) SyncDNSPolicies(_ context.Context, policies []proxy.DNSPolicy) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.DNSPolicies = policies
	return nil
}

func (m *MockProxyManager) SyncWAF(_ context.Context, cfg proxy.WAFConfig) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.WAFSyncs = append(m.WAFSyncs, cfg)
	return nil
}

func (m *MockProxyManager) SyncTrustedProxies(_ context.Context, cfg proxy.TrustedProxiesConfig) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.TrustedProxySyncs = append(m.TrustedProxySyncs, cfg)
	return nil
}

func (m *MockProxyManager) SyncCrowdSec(_ context.Context, cfg proxy.CrowdSecConfig) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.CrowdSecSyncs = append(m.CrowdSecSyncs, cfg)
	return nil
}

func (m *MockProxyManager) SyncCertificates(_ context.Context, _ []proxy.HostCertificate) error {
	return nil
}

func (m *MockProxyManager) SetDashboardRoute(_ context.Context, _, _ string) error { return nil }

func (m *MockProxyManager) UsesInternalIssuer(_ context.Context) (bool, error) { return false, nil }

func (m *MockProxyManager) EnsureRoute(ctx context.Context, cfg proxy.RouteConfig) (bool, error) {
	return true, m.AddRoute(ctx, cfg)
}
func (m *MockProxyManager) ListRoutes(_ context.Context) ([]proxy.RouteConfig, error) {
	return nil, nil
}

// MockReconciler implements handler.ReconcilerStatusProvider for testing.
type MockReconciler struct {
	mu                sync.Mutex
	ReconcileNowCalls int
	// OnCall, when set, is told "reconcile" on every ReconcileNow, so a test can record
	// the order of calls across mocks.
	OnCall       func(string)
	Status_      proxy.ReconcilerStatus
	ReconcileErr error
	WAF_         proxy.WAFState
	CrowdSec_    proxy.CrowdSecState
}

func (m *MockReconciler) WAF() proxy.WAFState {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.WAF_
}

func (m *MockReconciler) CrowdSec() proxy.CrowdSecState {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.CrowdSec_
}

func (m *MockReconciler) Status() proxy.ReconcilerStatus {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.Status_
}

func (m *MockReconciler) ReconcileNow(_ context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ReconcileNowCalls++
	if m.OnCall != nil {
		m.OnCall("reconcile")
	}
	return m.ReconcileErr
}

// MockCapabilities implements capability.Provider. Its zero value is a probe
// that could not see Caddy (a not-Known Set), which is also the default for a
// handler with no provider — so existing tests are unaffected by the gate.
type MockCapabilities struct {
	mu  sync.Mutex
	set capability.Set
}

// Set replaces what the probe reports.
func (m *MockCapabilities) Set(s capability.Set) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.set = s
}

func (m *MockCapabilities) Capabilities(context.Context) capability.Set {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.set
}

// MockAccessLog implements handler.AccessLogStatusProvider.
type MockAccessLog struct {
	mu sync.Mutex
	st logtailer.Status
}

func (m *MockAccessLog) Set(s logtailer.Status) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.st = s
}

func (m *MockAccessLog) Status() logtailer.Status {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.st
}

// MockWAFStats implements handler.WAFStatsProvider.
type MockWAFStats struct {
	mu sync.Mutex
	st waf.Stats
}

func (m *MockWAFStats) Set(s waf.Stats) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.st = s
}

func (m *MockWAFStats) Stats() waf.Stats {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.st
}

// MockProxyAdmin implements handler.ProxyAdminReader.
type MockProxyAdmin struct {
	mu         sync.Mutex
	MetricsOut string
	MetricsErr error
	Enabled    bool
	ConfigOut  string
	ConfigErr  error
}

func (m *MockProxyAdmin) Metrics(context.Context) ([]byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return []byte(m.MetricsOut), m.MetricsErr
}

func (m *MockProxyAdmin) MetricsEnabled(context.Context) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.Enabled, nil
}

func (m *MockProxyAdmin) RunningConfig(context.Context) ([]byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return []byte(m.ConfigOut), m.ConfigErr
}

// MockQueueInspector implements handler.QueueInspector for testing.
type MockQueueInspector struct {
	mu                  sync.Mutex
	Info                map[string]*asynq.QueueInfo // per-queue info; missing → zero-value
	ArchivedByQ         map[string]int              // counts returned by DeleteAllArchivedTasks
	RetryByQ            map[string]int              // counts returned by DeleteAllRetryTasks
	PendingByQ          map[string]int              // counts returned by DeleteAllPendingTasks
	DeleteArchivedCalls []string
	DeleteRetryCalls    []string
	DeletePendingCalls  []string
	DeleteTaskCalls     []string // "queue/id" for each DeleteTask call
	DeleteTaskErr       error    // if set, DeleteTask returns it (simulates active task)
}

func (m *MockQueueInspector) GetQueueInfo(queue string) (*asynq.QueueInfo, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if qi, ok := m.Info[queue]; ok {
		return qi, nil
	}
	return &asynq.QueueInfo{Queue: queue}, nil
}

func (m *MockQueueInspector) DeleteAllArchivedTasks(queue string) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.DeleteArchivedCalls = append(m.DeleteArchivedCalls, queue)
	return m.ArchivedByQ[queue], nil
}

func (m *MockQueueInspector) DeleteAllRetryTasks(queue string) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.DeleteRetryCalls = append(m.DeleteRetryCalls, queue)
	return m.RetryByQ[queue], nil
}

func (m *MockQueueInspector) DeleteAllPendingTasks(queue string) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.DeletePendingCalls = append(m.DeletePendingCalls, queue)
	return m.PendingByQ[queue], nil
}

func (m *MockQueueInspector) DeleteTask(queue, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.DeleteTaskCalls = append(m.DeleteTaskCalls, queue+"/"+id)
	return m.DeleteTaskErr
}

// EnqueuedTask records a task that was enqueued.
type EnqueuedTask struct {
	TypeName string
	Payload  []byte
	Queue    string
}

// MockTaskEnqueuer implements handler.TaskEnqueuer for testing.
type MockTaskEnqueuer struct {
	mu          sync.Mutex
	Tasks       []EnqueuedTask
	EnqueueErr  error // when set, Enqueue returns this error
	EnqueueOnce bool  // when true, EnqueueErr is cleared after first use
	// EnqueueTypeErr fails only the tasks of the named types.
	EnqueueTypeErr map[string]error
	// OnCall, when set, is told "enqueue:<type>" on every successful Enqueue.
	OnCall func(string)
}

func (m *MockTaskEnqueuer) Enqueue(task *asynq.Task, opts ...asynq.Option) (*asynq.TaskInfo, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.EnqueueErr != nil {
		err := m.EnqueueErr
		if m.EnqueueOnce {
			m.EnqueueErr = nil
		}
		return nil, err
	}

	if err := m.EnqueueTypeErr[task.Type()]; err != nil {
		return nil, err
	}

	if m.OnCall != nil {
		m.OnCall("enqueue:" + task.Type())
	}
	et := EnqueuedTask{
		TypeName: task.Type(),
		Payload:  task.Payload(),
	}
	m.Tasks = append(m.Tasks, et)
	return &asynq.TaskInfo{}, nil
}

func (m *MockContainerRuntime) ContainerStorage(_ context.Context, name string) (runtime.ContainerStorage, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.StorageByName[name], nil
}

// InspectContainerState returns InspectStates[name]; a name with no entry is absent
// (nil, nil), exactly as a missing container is for the real runtime.
func (m *MockContainerRuntime) InspectContainerState(_ context.Context, name string) (*runtime.ContainerState, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.InspectErr != nil {
		return nil, m.InspectErr
	}
	return m.InspectStates[name], nil
}
