package composeimport

import (
	"slices"
	"sort"

	"github.com/belune-hq/belune/internal/appports"
	"github.com/belune-hq/belune/internal/runtimesettings"
)

// Item statuses.
const (
	StatusMapped  = "mapped"
	StatusChoice  = "choice"
	StatusWarning = "warning"
	StatusRefused = "refused"
)

// Service kinds.
const (
	KindApplication = "application"
	KindDatabase    = "database"
	// whenContainer and whenDatabase limit an item to one way of running a service
	// that has a managed database offer.
	whenContainer = "container"
	whenDatabase  = "database"
)

// Plan is what an import would do. It is the contract the apply step is built on:
// the same input always gives the same bytes, and choices are keyed by item id.
type Plan struct {
	ProjectName       string           `json:"project_name"`
	AvailableProfiles []string         `json:"available_profiles"`
	Services          []PlannedService `json:"services"`
	Volumes           []PlannedVolume  `json:"volumes"`
	Items             []PlanItem       `json:"items"`
	Summary           PlanSummary      `json:"summary"`
	// Blocking is true when the default selection has a refusal. See Blocked.
	Blocking bool `json:"blocking"`
}

// PlannedService is one compose service.
type PlannedService struct {
	Name    string `json:"name"`
	Include bool   `json:"include"`
	// Kind is "database" when the managed database offer is on by default.
	Kind string `json:"kind"`
	// App is what would be created as an application, under every default choice.
	App           *PlannedApp    `json:"app"`
	DatabaseOffer *DatabaseOffer `json:"database_offer"`
}

// PlannedApp is the application an import would create.
type PlannedApp struct {
	Name  string `json:"name"`
	Image string `json:"image"`
	// Entrypoint and Command are argument lists exactly as compose resolved them,
	// never a shell string. null keeps the image's own; [] clears it.
	Entrypoint      []string                 `json:"entrypoint"`
	Command         []string                 `json:"command"`
	NetworkAlias    string                   `json:"network_alias"`
	Env             []PlannedEnvVar          `json:"env"`
	ContainerPort   int                      `json:"container_port"`
	HealthCheck     *PlannedHealthCheck      `json:"health_check"`
	Volumes         []PlannedVolumeMount     `json:"volumes"`
	HostMounts      []PlannedHostMount       `json:"host_mounts"`
	FileMounts      []PlannedFileMount       `json:"file_mounts"`
	Ports           []appports.Port          `json:"ports"`
	Domains         []PlannedDomain          `json:"domains"`
	RuntimeSettings runtimesettings.Settings `json:"runtime_settings"`
	Capabilities    []string                 `json:"capabilities"`
	Devices         []string                 `json:"devices"`
	NetworkParent   *string                  `json:"network_parent"`
	RunMode         string                   `json:"run_mode"`
	Dependencies    []PlannedDependency      `json:"dependencies"`
	CPULimit        float64                  `json:"cpu_limit"`
	MemoryLimit     int64                    `json:"memory_limit"`
	Replicas        int                      `json:"replicas"`
	ReadonlyRootfs  bool                     `json:"readonly_rootfs"`
	ContainerCaps   string                   `json:"container_caps"`
}

// PlannedEnvVar is one variable.
type PlannedEnvVar struct {
	Key    string `json:"key"`
	Value  string `json:"value"`
	Secret bool   `json:"secret"`
}

// PlannedHealthCheck is a command health check.
type PlannedHealthCheck struct {
	Command            string `json:"command"`
	IntervalSeconds    int    `json:"interval_seconds"`
	TimeoutSeconds     int    `json:"timeout_seconds"`
	Retries            int    `json:"retries"`
	StartPeriodSeconds int    `json:"start_period_seconds"`
}

// PlannedVolumeMount is a persistent volume of one application.
type PlannedVolumeMount struct {
	Name      string `json:"name"`
	MountPath string `json:"mount_path"`
	// ExternalName is set when an existing Docker volume is adopted.
	ExternalName string `json:"external_name,omitempty"`
}

// PlannedHostMount is a host path mount.
type PlannedHostMount struct {
	HostPath  string `json:"host_path"`
	MountPath string `json:"mount_path"`
	ReadOnly  bool   `json:"read_only"`
}

// PlannedFileMount is a file written into the container.
type PlannedFileMount struct {
	MountPath string `json:"mount_path"`
	Content   string `json:"content"`
	IsSecret  bool   `json:"is_secret"`
	FileMode  string `json:"file_mode"`
}

// PlannedDomain is a hostname routed to the application.
type PlannedDomain struct {
	Hostname string `json:"hostname"`
	Port     int    `json:"port"`
}

// PlannedDependency is one thing the application's deploy waits for.
type PlannedDependency struct {
	Name      string `json:"name"`
	Kind      string `json:"kind"`
	Condition string `json:"condition"`
}

// DatabaseOffer is the offer to run a service as a managed database instead.
type DatabaseOffer struct {
	Engine       string              `json:"engine"`
	Version      string              `json:"version"`
	DefaultOn    bool                `json:"default_on"`
	NetworkAlias string              `json:"network_alias"`
	Credentials  DatabaseCredentials `json:"credentials"`
	// ReferencedBy lists "service.VARIABLE" entries of other services that mention
	// this service's name. Information only: nothing is rewritten.
	ReferencedBy []string `json:"referenced_by"`
	// Reasons says why the offer is off by default.
	Reasons []string `json:"reasons"`
}

// DatabaseCredentials are carried from the file's environment. An empty field
// takes the managed database's own default.
type DatabaseCredentials struct {
	User         string `json:"user"`
	Password     string `json:"password"`
	DatabaseName string `json:"database_name"`
	RootPassword string `json:"root_password"`
}

// Volume states.
const (
	VolumeNew     = "new"
	VolumeExists  = "exists"
	VolumeClaimed = "claimed"
)

// PlannedVolume is a named volume of the compose file and what the server already has
// under the name compose gives it.
type PlannedVolume struct {
	ComposeName string `json:"compose_name"`
	DockerName  string `json:"docker_name"`
	State       string `json:"state"`
}

// PlanItem is one thing the plan says about the file.
type PlanItem struct {
	// ID is stable and deterministic: the apply step keys the user's choices by it.
	ID      string `json:"id"`
	Service string `json:"service"`
	Field   string `json:"field"`
	Status  string `json:"status"`
	// AdminOnly marks something only an administrator may have.
	AdminOnly bool         `json:"admin_only"`
	Message   string       `json:"message"`
	Options   []PlanOption `json:"options,omitempty"`
	// With: a refusal that applies only while ALL of these services are included too.
	With []string `json:"with,omitempty"`
	// WithAny: a refusal that applies only while AT LEAST ONE of these services is
	// included too.
	WithAny []string `json:"with_any,omitempty"`
	// Without: a refusal that applies only while these services are left out.
	Without []string `json:"without,omitempty"`
	// When is "container" or "database" for an item that applies only to that way of
	// running a service with a managed database offer.
	When string `json:"when,omitempty"`
	// File: a choice that asks for a file's contents. It is the key in Input.Files
	// that supplies them.
	File string `json:"file,omitempty"`
	// Group is the same on every refusal that states one fact about several
	// services, so it can be shown once. Display only.
	Group string `json:"group,omitempty"`
}

// PlanOption is one answer to a choice.
type PlanOption struct {
	ID      string `json:"id"`
	Label   string `json:"label"`
	Default bool   `json:"default"`
	// HostPort is the host port this answer publishes on.
	HostPort int `json:"host_port,omitempty"`
}

// PlanSummary counts the items by status.
type PlanSummary struct {
	Mapped  int `json:"mapped"`
	Choice  int `json:"choice"`
	Warning int `json:"warning"`
	Refused int `json:"refused"`
}

// VolumeFact is what the server knows about one Docker volume name.
type VolumeFact struct {
	Exists bool
	// Managed: the volume carries Belune's own labels.
	Managed bool
	// ClaimedBy names the application or database that already owns it.
	ClaimedBy string
	// ClaimedInTarget: that owner is in the project being imported into.
	ClaimedInTarget bool
}

// Facts is what planning needs to know about the server. The caller gathers it.
type Facts struct {
	ExistingVolumes map[string]VolumeFact // by real Docker name
	ProjectAliases  map[string]string     // name in the target project -> what holds it
	// ReservedAliases are the bare hosts of URLs Belune is configured to dial.
	ReservedAliases []string
	// AliasesSupported is false on Docker older than 28.
	AliasesSupported bool
	HostPorts        map[string]string // "tcp/25565" -> what already publishes it
}

// Blocked reports whether any refusal applies to a selection: included says which
// services are imported, and kinds how each one runs ("application" or "database").
func Blocked(items []PlanItem, included map[string]bool, kinds map[string]string) bool {
	return len(Refusals(items, included, kinds)) > 0
}

// Refusals is the refusals that apply to a selection.
func Refusals(items []PlanItem, included map[string]bool, kinds map[string]string) []PlanItem {
	var out []PlanItem
	for _, it := range items {
		if it.Status != StatusRefused {
			continue
		}
		if it.Service != "" && !included[it.Service] {
			continue
		}
		if it.When == whenContainer && kinds[it.Service] == KindDatabase {
			continue
		}
		if it.When == whenDatabase && kinds[it.Service] != KindDatabase {
			continue
		}
		if slices.ContainsFunc(it.With, func(s string) bool { return !included[s] }) {
			continue
		}
		if len(it.WithAny) > 0 && !slices.ContainsFunc(it.WithAny, func(s string) bool { return included[s] }) {
			continue
		}
		if slices.ContainsFunc(it.Without, func(s string) bool { return included[s] }) {
			continue
		}
		out = append(out, it)
	}
	return out
}

// Selection is the plan's default choice of services and kinds.
func (p *Plan) Selection() (included map[string]bool, kinds map[string]string) {
	included, kinds = map[string]bool{}, map[string]string{}
	for _, s := range p.Services {
		included[s.Name] = s.Include
		kinds[s.Name] = s.Kind
	}
	return included, kinds
}

// finish orders the items, counts them and decides blocking. Project-wide items
// come first, then each service's in the order they were added.
func (p *Plan) finish() {
	sort.SliceStable(p.Items, func(i, j int) bool { return p.Items[i].Service < p.Items[j].Service })
	seen := map[string]int{}
	p.Summary = PlanSummary{}
	for i := range p.Items {
		id := p.Items[i].ID
		seen[id]++
		if n := seen[id]; n > 1 {
			p.Items[i].ID = id + "#" + itoa(n)
		}
		switch p.Items[i].Status {
		case StatusMapped:
			p.Summary.Mapped++
		case StatusChoice:
			p.Summary.Choice++
		case StatusWarning:
			p.Summary.Warning++
		case StatusRefused:
			p.Summary.Refused++
		}
	}
	included, kinds := p.Selection()
	p.Blocking = Blocked(p.Items, included, kinds)
}
