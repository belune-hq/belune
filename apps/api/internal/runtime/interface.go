package runtime

import (
	"context"
	"errors"
	"io"
	"time"

	"github.com/belune-hq/belune/internal/runtimesettings"
)

// TerminalExecSession represents an active exec session with TTY in a container.
type TerminalExecSession struct {
	ExecID string
	RWC    io.ReadWriteCloser // combined stdin+stdout stream (TTY mode — no mux header)
}

// BindMount is a single host-path → container-path mount. Used for read-only
// file/config mounts, where Source is a managed host file the deploy worker
// wrote (never a user-chosen host path).
type BindMount struct {
	Source string // host path
	Target string // container path
}

// HostMount is a user-chosen host directory bound into a container.
//
// ⛔ It is created through HostConfig.Mounts, never the legacy Binds strings.
// With Binds, Docker CREATES a missing source directory (root-owned) and starts
// the container happily, so a typo like /mnt/meida deploys green with an empty
// library. With Mounts, Docker refuses ("bind source path does not exist") and the
// deploy fails with that message. The API cannot os.Stat the path itself: it runs
// in a container, so it would be checking its own filesystem, not the host's.
type HostMount struct {
	Source   string // host path
	Target   string // container path
	ReadOnly bool
}

// PortBinding publishes one container port on the host.
type PortBinding struct {
	HostIP        string // "" = all interfaces
	HostPort      int
	ContainerPort int
	Protocol      string // "tcp" or "udp"
}

// ContainerState is what an inspect says about one container, for callers that
// need more than the list summary carries.
type ContainerState struct {
	ID string
	// ImageID is the content-addressed image (sha256:...), unlike ContainerInfo.Image,
	// which is whatever name the container was created with.
	ImageID string
	Labels  map[string]string
	// Status is Docker's state: running, restarting, exited, created, ...
	Status string
	// Error is State.Error: why the last start failed ("address already in use").
	Error    string
	ExitCode int
	// Health is Docker's health verdict: "starting", "healthy", "unhealthy", or ""
	// when the container has no HEALTHCHECK. Distinct from "none" on purpose: this
	// field is read straight off the inspect, where no check means no State.Health.
	Health string
	// RestartPolicy is HostConfig.RestartPolicy.Name ("no", "unless-stopped", ...) and
	// RestartCount how often Docker has restarted it. A job's container must read "no"
	// and 0 however long ago it exited.
	RestartPolicy string
	RestartCount  int
	// StartedAt is when the current (or last) run started; zero if never started.
	StartedAt time.Time
}

// ErrContainerNotFound means the named container does not exist.
var ErrContainerNotFound = errors.New("no such container")

type ContainerConfig struct {
	AutoRemove bool // One-shot helpers clean themselves up if their caller exits.
	// RestartPolicy is Docker's restart policy name. Empty keeps today's behaviour
	// (unless-stopped, or no for AutoRemove). A job sets "no": with unless-stopped
	// Docker restarts a container that exited 0, forever, and AutoRemove is no
	// substitute because it deletes the logs the Logs tab shows for the last run.
	RestartPolicy string
	Name          string
	Image         string
	Env           map[string]string
	Ports         map[string]string // host:container
	// PortBindings publish ports with a per-port bind address and protocol, which
	// Ports/HostBindIP cannot say (one bind IP for every port, TCP only). Used by the
	// per-application port proxy; databases keep using Ports.
	PortBindings  []PortBinding
	HostBindIP    string            // host IP for port bindings (empty = 0.0.0.0; "127.0.0.1" = loopback only)
	Volumes       map[string]string // host:container
	ReadOnlyBinds []BindMount       // host-file → container-path, mounted read-only (file/config mounts)
	HostMounts    []HostMount       // user-chosen host paths, bound via Mounts (see HostMount)
	Network       string
	// NetworkAliases are extra DNS names for the container on Network. A container's
	// own name is always resolvable; an alias lets a STABLE name follow whichever
	// generation is live, which a rolling deploy needs because the generations have
	// different container names. An alias equal to the container's own name is
	// harmless.
	NetworkAliases []string
	Cmd            []string
	// Entrypoint overrides the image's ENTRYPOINT. ⚠️ nil and empty are DIFFERENT
	// here, and must never be conflated on the way to Docker: nil inherits the
	// image's entrypoint, while an empty non-nil slice CLEARS it. Leave it nil
	// unless something must be run regardless of how the image was built.
	Entrypoint      []string
	Labels          map[string]string
	CPULimit        float64 // CPU cores (0 = unlimited, e.g. 0.5 = half a core)
	MemoryLimit     int64   // bytes (0 = unlimited, e.g. 536870912 = 512 MB)
	HealthCheckPath string  // HTTP path for control-plane polling after deploy (e.g. /healthz); empty = skip

	// Command health check — a native Docker HEALTHCHECK run inside the
	// container. Empty HealthCheckCommand means no HEALTHCHECK is set, leaving
	// whatever the image declares (usually none). Zero durations/retries are
	// resolved to platform defaults by the caller before this is populated.
	HealthCheckCommand     string        // shell command; run as CMD-SHELL
	HealthCheckInterval    time.Duration // between checks
	HealthCheckTimeout     time.Duration // per check
	HealthCheckRetries     int           // consecutive failures before unhealthy
	HealthCheckStartPeriod time.Duration // grace window where failures do not count

	// Security hardening — applied as-is to the Docker HostConfig. Defaults
	// (zero-value) preserve legacy permissive behaviour so this struct can be
	// embedded by managed-database provisioning that has different needs.
	//
	// For user app containers, deploy_task.go fills these with:
	//   CapDrop=["ALL"], SecurityOpt=["no-new-privileges"], ReadonlyRootfs=true,
	//   Tmpfs={"/tmp":"", "/run":""}
	CapDrop        []string          // capabilities to drop (e.g. "ALL")
	CapAdd         []string          // capabilities to add back (e.g. "NET_BIND_SERVICE")
	SecurityOpt    []string          // security options (e.g. "no-new-privileges")
	ReadonlyRootfs bool              // when true, container rootfs is read-only
	Tmpfs          map[string]string // path → mount options (empty options OK)

	// Per-application runtime settings (internal/runtimesettings). Every zero or
	// nil value means "unset", so a config without them is byte-for-byte what it
	// was before they existed.
	ShmSize     int64    // bytes; HostConfig.ShmSize
	User        string   // Config.User
	Init        *bool    // HostConfig.Init
	WorkingDir  string   // Config.WorkingDir
	StopSignal  string   // Config.StopSignal
	StopTimeout *int     // Config.StopTimeout, seconds; what StopContainer honours
	Ulimits     []Ulimit // HostConfig.Ulimits
	ExtraHosts  []string // HostConfig.ExtraHosts, "name:ip" or "name:host-gateway"

	Devices []Device // host devices mapped into the container

	// JoinNetworkOf is a container NAME: run inside that container's network
	// namespace (NetworkMode "container:<name>"). The new container has no network,
	// address, alias, port or hosts entry of its own, so CreateContainer REFUSES a
	// config that asks for any of them.
	JoinNetworkOf string
}

// Device is one host device mapped into a container.
type Device struct {
	HostPath, ContainerPath string
	Permissions             string // cgroup permissions, e.g. "rwm"
}

// Ulimit is one resource limit; -1 means unlimited where the validator allows it.
type Ulimit struct {
	Name       string
	Soft, Hard int64
}

// MaxStopGrace is the longest stop grace an application may ask for. ⛔ Every
// caller that WAITS OUT a stop must give its context at least this plus a margin:
// a deadline shorter than the container's grace cancels the stop partway, leaving
// the container down and the next Docker call silently doing nothing.
const MaxStopGrace = runtimesettings.MaxStopGrace

// DefaultStopGrace is what a container with no StopTimeout of its own gets.
const DefaultStopGrace = runtimesettings.DefaultStopGraceSeconds

// ContainerStorage identifies the image and actual mounts of one container.
type ContainerStorage struct {
	Image  string
	Mounts []ContainerMount
}
type ContainerMount struct {
	Type        string
	Name        string
	Destination string
	Writable    bool
}

type ContainerInfo struct {
	// VolumeNames come from Docker summaries, including stopped containers.
	VolumeNames []string
	ID          string
	Name        string
	Image       string
	Status      string
	Ports       map[string]string
	Labels      map[string]string
	CreatedAt   time.Time
	// Addrs are the container's IP addresses, one per network it is attached to.
	// Empty for a container that is not running.
	Addrs []string
}

// LabelHelper marks the throwaway containers RunHelper starts to do work inside
// a volume (backup, restore, snapshot). They carry the managed-by label like
// everything else, so they appear in ListContainers — but they are unnamed, so
// no database row can ever vouch for one and the orphan sweep would treat a
// healthy in-flight restore as garbage. It lives here rather than in the Docker
// package because the writer and the reader are on opposite sides of this
// interface, and a constant either of them can rename privately is a constant
// that will drift.
const LabelHelper = "belune-helper"

// LabelUpdateHelper additionally marks the ONE helper kind that must never run
// twice at once: the self-updater. LabelHelper alone cannot answer "is an
// update already running" — backup, restore and snapshot helpers all carry it,
// and a running volume restore must not block an update (or vice versa). It
// lives beside LabelHelper for the same reason: SpawnUpdateHelper writes it and
// the handler's conflict check reads it, on opposite sides of this interface.
const LabelUpdateHelper = "belune-update"

// LabelApplicationID and LabelDatabaseID tie a container back to the row that
// owns it. They live here for the same reason as LabelHelper: the deploy and
// provision workers write them, the event watcher and the orphan sweep read
// them, and a constant either side could rename privately is one that will
// drift. The orphan sweep deletes what it cannot match, so drift there is not
// a cosmetic bug.
//
// LabelProcessType and LabelInstanceIdx say WHICH container of an application
// this is. They are written on create only, so a container created before they
// existed carries neither until its application is redeployed: any reader must
// have a way to identify it that does not need them (the event watcher falls
// back to the stored container name), exactly as the orphan sweep keeps the
// legacy names as its pre-label fallback.
const (
	LabelApplicationID = "application-id"
	LabelDatabaseID    = "database-id"
	LabelProcessType   = "process-type"
	LabelDeploymentID  = "deployment-id"
	LabelInstanceIdx   = "instance-idx"
)

// LabelPortProxyFor marks an application's port-proxy container (the layer-4 proxy
// behind its published TCP/UDP ports) and carries the application id.
//
// ⛔ It is deliberately NOT LabelApplicationID. That label means "this is an
// instance of the application": the event watcher, log collector, metrics and the
// deploy path all read it, and a running proxy carrying it could mark a stopped
// application running. The orphan sweep reads THIS label instead, so a proxy whose
// application is gone is still reaped.
//
// LabelPortProxyConfig is the sha256 of the rendered config plus the image id, for
// drift detection.
const (
	LabelPortProxyFor    = "port-proxy-for"
	LabelPortProxyConfig = "port-proxy-config"
)

// ContainerResourceStats holds resource usage stats for a single container.
type ContainerResourceStats struct {
	CPUPercent     float64
	MemoryUsage    int64
	MemoryLimit    int64
	NetworkRxBytes int64
	NetworkTxBytes int64
}

// ContainerRuntime abstracts container operations.
type ContainerRuntime interface {
	CreateContainer(ctx context.Context, cfg ContainerConfig) (string, error)
	StartContainer(ctx context.Context, id string) error
	StopContainer(ctx context.Context, id string) error
	// WaitContainer blocks until the container is no longer running and returns its
	// exit code. A container that already exited returns at once. It does not stop
	// the container when ctx ends: the caller decides what a timeout means.
	WaitContainer(ctx context.Context, id string) (int, error)
	RemoveContainer(ctx context.Context, id string) error
	// ContainerExists reports whether a container with the given name (or ID) is
	// present on the host, running or stopped. A missing container is (false,
	// nil); other failures are surfaced as errors. Lets callers tell a genuinely
	// removed container apart from a merely-stopped one (e.g. to offer Reload).
	ContainerExists(ctx context.Context, name string) (bool, error)
	// RestartContainer restarts a container in place, giving it `timeout` seconds
	// to stop gracefully before it is killed.
	RestartContainer(ctx context.Context, id string, timeout int) error
	// UpdateContainerResources applies CPU (cores) / memory (bytes) limits to a
	// running container without recreating it. Zero means unlimited.
	UpdateContainerResources(ctx context.Context, id string, cpuCores float64, memoryBytes int64) error
	ContainerLogs(ctx context.Context, id string, follow bool) (io.ReadCloser, error)
	// ContainerLogsSince streams logs from a container starting at the given time.
	// Pass time.Now() to receive only new log lines (no backlog).
	ContainerLogsSince(ctx context.Context, id string, since time.Time) (io.ReadCloser, error)
	// ContainerLogsTail returns at most the last `tail` lines of a container's
	// logs and does not follow. Bounded on purpose: the platform log viewer must
	// not read the whole (up to hundreds of MB) json-file history to show recent
	// lines. The stream is stdcopy-multiplexed for non-TTY containers.
	ContainerLogsTail(ctx context.Context, id string, tail int) (io.ReadCloser, error)
	ListContainers(ctx context.Context) ([]ContainerInfo, error)
	// ListAllContainers lists every container on the host (running and stopped),
	// including ones not managed by the platform. Read-only; powers the admin
	// Docker inspect page. Unlike ListContainers it does not filter by the
	// managed-by label.
	ListAllContainers(ctx context.Context) ([]ContainerInfo, error)
	// ListSystemContainers lists Belune's own infrastructure containers — the ones
	// carrying the belune-system label, currently just the Caddy proxy.
	//
	// These deliberately do NOT carry the managed-by label that ListContainers
	// filters on: that label marks containers the platform owns and may reap, and
	// the cleanup worker treats anything wearing it with no matching database row
	// as an orphan. Labelling the proxy that way would eventually delete it. So
	// system containers need a lookup of their own; the log collector uses it to
	// read Caddy's logs, which is where ACME failure reasons come from.
	ListSystemContainers(ctx context.Context) ([]ContainerInfo, error)
	// ListImages lists all images on the host (read-only, admin inspect page).
	ListImages(ctx context.Context) ([]ImageInfo, error)
	// ResolveImageDigest inspects a locally-present image reference and returns a
	// digest-pinned reference ("repo@sha256:…") from its RepoDigests. Returns an
	// empty string (nil error) when the image has no repo digest (e.g. built
	// locally, never pushed). Used to pin database / prebuilt-image versions so
	// recreates don't silently follow a moved mutable tag.
	ResolveImageDigest(ctx context.Context, ref string) (string, error)
	// ListVolumes lists all volumes on the host with on-disk sizes (read-only).
	ListVolumes(ctx context.Context) ([]VolumeInfo, error)
	// InspectVolume looks one volume up by name, without the disk-usage scan
	// ListVolumes pays. It returns (nil, nil) when no such volume exists; Size and
	// DaemonAPIVersion is the Docker API version the daemon speaks.
	DaemonAPIVersion(ctx context.Context) (string, error)

	// RefCount are not measured.
	InspectVolume(ctx context.Context, name string) (*VolumeInfo, error)
	// ListNetworks lists all networks on the host with attached containers (read-only).
	ListNetworks(ctx context.Context) ([]NetworkInfo, error)
	// SystemInfo returns a trimmed `docker info` for the overview page (read-only).
	SystemInfo(ctx context.Context) (*DockerSystemInfo, error)
	// SystemDiskUsage returns a `docker system df` summary (read-only).
	SystemDiskUsage(ctx context.Context) (*DockerDiskUsage, error)
	PullImage(ctx context.Context, image string, auth *RegistryAuth) error
	// BuildImage builds a Dockerfile and fails on any error the daemon reports,
	// including the ones it streams inside a 200 response. Build output lines go
	// to output, which may be nil.
	BuildImage(ctx context.Context, contextDir, dockerfile, tag string, output io.Writer) error
	// LoadImage loads a docker-save tarball (a BuildKit build's export) and fails
	// on streamed daemon errors or when tag is absent afterwards.
	LoadImage(ctx context.Context, tarball io.Reader, tag string, output io.Writer) error
	CreateNetwork(ctx context.Context, name string) error
	RemoveNetwork(ctx context.Context, name string) error
	// ConnectContainerToNetwork attaches one of Belune's own containers to a
	// project network, below its own networks in priority. It returns
	// ErrContainerNotFound when there is no such container.
	ConnectContainerToNetwork(ctx context.Context, containerID, networkName string) error
	// SetNetworkAliases replaces a container's extra DNS names on a network.
	SetNetworkAliases(ctx context.Context, containerID, networkName string, aliases []string) error
	// NetworkPeerNames lists the names resolvable on containerID's networks,
	// except those skip selects.
	NetworkPeerNames(ctx context.Context, containerID string, skip func(network string) bool) ([]string, error)
	CreateVolume(ctx context.Context, name string) error
	// CreateCacheVolume creates (or no-ops on) a Docker volume labelled as a
	// build cache. The cache label opts the volume out of PruneVolumes so the
	// periodic cleanup worker cannot wipe layer history between builds.
	CreateCacheVolume(ctx context.Context, name string) error
	// CreateDataVolume creates (or no-ops on) a Docker volume labelled as
	// persistent application data. The data label opts the volume out of
	// PruneVolumes so the cleanup worker cannot delete user data while an app's
	// container is absent between deploys. Idempotent.
	CreateDataVolume(ctx context.Context, name string) error
	// VolumeSize reports the on-disk size in bytes of a named volume, or
	// (0, nil) when the volume does not exist. Used to surface per-app cache
	// usage in the UI.
	VolumeSize(ctx context.Context, name string) (int64, error)
	// VolumeSizes reports on-disk sizes for multiple volumes in a single
	// Docker DiskUsage call. Use this when you need sizes for several volumes
	// at once — DiskUsage computes sizes for every volume on the host, so
	// calling VolumeSize N times does N full scans.
	VolumeSizes(ctx context.Context, names []string) (map[string]int64, error)
	RemoveVolume(ctx context.Context, name string) error
	RemoveImage(ctx context.Context, image string) error
	PruneImages(ctx context.Context) error
	PruneVolumes(ctx context.Context, keep []string) error
	// PruneBuildCache reclaims build caches: it removes the platform's per-app
	// CNB cache volumes (labelled belune-cache, which PruneVolumes deliberately
	// preserves) and prunes the BuildKit builder cache. Disposable — the next
	// build repopulates them.
	PruneBuildCache(ctx context.Context) error
	// ImageExists reports whether an image is present in the local store.
	// "not found" is (false, nil); other failures are surfaced as errors.
	ImageExists(ctx context.Context, ref string) (bool, error)
	ContainerStats(ctx context.Context, containerID string) (*ContainerResourceStats, error)
	// ContainerHealth returns Docker's health status for a container: one of
	// "healthy", "unhealthy", "starting", or "none" (no HEALTHCHECK configured).
	ContainerHealth(ctx context.Context, containerID string) (string, error)
	ContainerStorage(ctx context.Context, containerID string) (ContainerStorage, error)
	// InspectContainerState inspects a container by name or ID. A missing container
	// is (nil, nil), so a caller can tell "absent" from "Docker failed".
	InspectContainerState(ctx context.Context, nameOrID string) (*ContainerState, error)
	ContainerEvents(ctx context.Context, filters map[string][]string) (<-chan ContainerEvent, <-chan error)
	// ContainerExecTTY creates a new exec session in the named container with TTY enabled.
	// cmd is the command to run (e.g. ["sh"] or ["bash"]).
	// Returns a TerminalExecSession with an exec ID (for resize) and a combined RWC.
	ContainerExecTTY(ctx context.Context, containerName string, cmd []string) (*TerminalExecSession, error)
	// HostShellSession launches a privileged helper container in the host's PID
	// namespace and execs a root shell into the host via nsenter, using `image`
	// (which must contain nsenter). The returned session's RWC.Close() removes the
	// helper. Grants host root — callers must gate it hard.
	HostShellSession(ctx context.Context, image string) (*TerminalExecSession, error)
	// ContainerExecResize resizes the PTY for the given exec session.
	ContainerExecResize(ctx context.Context, execID string, rows, cols uint) error
	// ContainerExec runs a command in the named container without a TTY and
	// blocks until it exits. stdin (if non-nil) is streamed to the command;
	// stdout and stderr are written to the respective writers (either may be
	// nil to discard). Returns the command's exit code. Used for managed-database
	// logical dump/restore (pg_dump → stdout file, restore ← stdin file).
	ContainerExec(ctx context.Context, containerName string, cmd []string, stdin io.Reader, stdout, stderr io.Writer) (int, error)
	// RunHelper creates and runs a short-lived container to completion, streaming
	// stdin in and stdout/stderr out (stdcopy-demuxed, non-TTY), then removes it.
	// Used for cold volume tar snapshot/restore against a stopped database's
	// volume (the helper mounts the volume and runs tar). Returns the exit code.
	RunHelper(ctx context.Context, cfg ContainerConfig, stdin io.Reader, stdout, stderr io.Writer) (int, error)
	// SpawnUpdateHelper launches a detached container from the TARGET
	// image that runs `/usr/local/bin/belune-update <version>` against the host
	// install directory, then exits on its own. Unlike RunHelper it is NOT attached to or waited on —
	// it must outlive the caller, because `docker compose up -d` inside it is
	// what replaces the calling (belune) container. Returns the helper's
	// container ID immediately after it starts. Labelled LabelHelper, same as
	// RunHelper's containers, so the orphan reaper spares it while running and
	// reaps it like any other exited helper afterward.
	SpawnUpdateHelper(ctx context.Context, cfg UpdateHelperConfig) (string, error)
}

// UpdateHelperConfig configures the detached self-update helper started by
// SpawnUpdateHelper.
type UpdateHelperConfig struct {
	// TargetImage is the image of the release being installed, NOT Belune's
	// current one: the helper runs the updater baked into it, so a fix to the
	// updater reaches the very update that installs it. The caller must have
	// pulled it already — container creation fails on an absent image, and a
	// failed pull has to abort before anything on the host is touched.
	TargetImage string
	// WorkingDir is the host's compose project directory — where
	// docker-compose.yml, .env and scripts/ live — read off this container's
	// own com.docker.compose.project.working_dir label. Bind-mounted into the
	// helper at the SAME path, so the updater's relative paths resolve exactly
	// as they would running directly on the host. The updater itself is NOT
	// under this mount (it is /usr/local/bin/belune-update in the image), which
	// is what stops it resolving to the host's older copy.
	WorkingDir string
	// Version is the target release, passed to belune-update as its sole
	// argument. Always resolved from the cached manifest ahead of time, never
	// re-resolved inside the helper — the operator updates to exactly the
	// version the Server-page card showed them, not whatever happens to be
	// latest by the time the helper runs.
	Version string
}

// ContainerEvent represents a Docker container lifecycle event.
type ContainerEvent struct {
	ContainerID   string
	ContainerName string
	Status        string // start, stop, die, restart, oom
	Labels        map[string]string
	Time          time.Time
}

// ImageInfo describes a Docker image for the read-only admin inspect view.
type ImageInfo struct {
	ID         string
	RepoTags   []string
	Size       int64
	SharedSize int64 // shared layer bytes; -1 if not computed
	Containers int64 // containers using this image; -1 if unknown
	Dangling   bool  // untagged (no usable RepoTags)
	Labels     map[string]string
	CreatedAt  time.Time
}

// VolumeInfo describes a Docker volume for the read-only admin inspect view.
type VolumeInfo struct {
	Name       string
	Driver     string
	Mountpoint string
	Scope      string
	Size       int64 // on-disk bytes; -1 if unknown
	RefCount   int64 // containers referencing; -1 if unknown
	Labels     map[string]string
	CreatedAt  time.Time
}

// NetworkContainer is a container attached to a Docker network.
type NetworkContainer struct {
	ID          string
	Name        string
	IPv4Address string
}

// NetworkInfo describes a Docker network for the read-only admin inspect view.
type NetworkInfo struct {
	ID         string
	Name       string
	Driver     string
	Scope      string
	Internal   bool
	Labels     map[string]string
	CreatedAt  time.Time
	Containers []NetworkContainer
	// Subnets are the network's address ranges (IPAM), as CIDRs.
	Subnets []string
	// Gateways are the networks' gateway addresses (IPAM), as bare IPs. Traffic that
	// Docker's userland proxy forwards (a client on loopback, or an IPv6 client
	// reaching an IPv4 container) arrives from the gateway, not from the client.
	Gateways []string
}

// DockerSystemInfo is a trimmed view of `docker info` for the overview page.
// JSON tags are snake_case because it is returned directly on the admin API.
type DockerSystemInfo struct {
	ServerVersion     string `json:"server_version"`
	OperatingSystem   string `json:"operating_system"`
	OSType            string `json:"os_type"`
	Architecture      string `json:"architecture"`
	KernelVersion     string `json:"kernel_version"`
	StorageDriver     string `json:"storage_driver"`
	LoggingDriver     string `json:"logging_driver"`
	CgroupDriver      string `json:"cgroup_driver"`
	NCPU              int    `json:"ncpu"`
	MemTotal          int64  `json:"mem_total"`
	DockerRootDir     string `json:"docker_root_dir"`
	Name              string `json:"name"`
	Containers        int    `json:"containers"`
	ContainersRunning int    `json:"containers_running"`
	ContainersPaused  int    `json:"containers_paused"`
	ContainersStopped int    `json:"containers_stopped"`
	Images            int    `json:"images"`
}

// DiskUsageEntry summarizes disk usage for one Docker object type.
type DiskUsageEntry struct {
	Count       int   `json:"count"`
	Size        int64 `json:"size"`
	Reclaimable int64 `json:"reclaimable"`
}

// DockerDiskUsage summarizes `docker system df` for the overview page.
type DockerDiskUsage struct {
	LayersSize int64          `json:"layers_size"`
	Images     DiskUsageEntry `json:"images"`
	Containers DiskUsageEntry `json:"containers"`
	Volumes    DiskUsageEntry `json:"volumes"`
	BuildCache DiskUsageEntry `json:"build_cache"`
}
