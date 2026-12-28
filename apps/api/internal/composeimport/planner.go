package composeimport

import (
	"cmp"
	"fmt"
	"maps"
	"path"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/compose-spec/compose-go/v2/template"
	"github.com/compose-spec/compose-go/v2/types"

	"github.com/belune-hq/belune/internal/appports"
	"github.com/belune-hq/belune/internal/depwait"
)

const roleAdmin = "admin"

// planner carries one planning run. Everything it iterates is sorted first, so the
// same input gives the same plan.
type planner struct {
	p     *types.Project
	in    Input
	admin bool
	facts Facts
	plan  *Plan

	raw      []map[string]any
	names    []string // enabled services, sorted
	services map[string]*state
	// usedHostPorts is every "proto/port" the plan already publishes.
	usedHostPorts map[string]string
	budget        *budget
	aliases       map[string]bool // network aliases already given out
	renamed       []rename
	envFiles      map[string]parsedEnv
	variables     int   // environment variables built so far
	content       int   // and their bytes
	failed        error // the request is too large to plan
	strings       map[string]stringVariables
	files         map[string]string      // supplied files by cleaned path
	envIndex      map[string]*references // who mentions which service in `environment`
	// answers holds the selected option of every choice item. nil while the plan
	// of the defaults is being made.
	answers map[string]string
}

// state is what the planner learns about one service and needs across services.
type state struct {
	svc      types.ServiceConfig
	app      *PlannedApp
	include  bool
	offer    *DatabaseOffer
	job      bool
	parent   string // network parent, "" when none
	children []string
	// publishable counts published ports, which stop a service becoming a job.
	publishable int
	// mounts are the volume and directory sources, for the sharing check.
	mounts []mountSource
	// managed: the selection runs the service as a managed database.
	managed bool
	// hasVolume and writableHost limit replicas, as the scale validator does.
	hasVolume, writableHost bool
}

type mountSource struct {
	kind   string // "volume", "dir" or "path"
	source string
	item   string
}

// BuildPlan says what importing p would do. It is PURE: it reads nothing but its
// arguments. p comes from Load with the same input.
//
// choices maps an item id to one of that item's option ids. nil gives the plan as
// offered. Non-nil, even empty, RESOLVES that selection: every item takes its
// answer or its default, and an answer that needs something which was not sent is
// refused. An answer the plan of the defaults did not offer is an InputError.
func BuildPlan(p *types.Project, in Input, role string, f Facts, choices map[string]string) (*Plan, error) {
	offered, err := build(p, in, role, f, nil)
	if err != nil || choices == nil {
		return offered, err
	}
	answers, err := answersTo(offered, in, choices)
	if err != nil {
		return nil, err
	}
	return build(p, in, role, f, answers)
}

// answersTo checks the choices against what was offered and fills in the defaults.
func answersTo(offered *Plan, in Input, choices map[string]string) (map[string]string, error) {
	answers := map[string]string{}
	items := map[string]PlanItem{}
	for _, it := range offered.Items {
		items[it.ID] = it
		for _, o := range it.Options {
			if o.Default {
				answers[it.ID] = o.ID
			}
		}
	}
	for _, id := range slices.Sorted(maps.Keys(choices)) {
		it, ok := items[id]
		switch {
		case !ok:
			return nil, inputErrorf("choice %q: the plan has no such item", id)
		case it.Status != StatusChoice:
			return nil, inputErrorf("choice %q: this item is not a choice", id)
		case !slices.ContainsFunc(it.Options, func(o PlanOption) bool { return o.ID == choices[id] }):
			return nil, inputErrorf("choice %q: %q is not one of its options", id, choices[id])
		}
		answers[id] = choices[id]
	}
	for _, id := range slices.Sorted(maps.Keys(in.Allowlists)) {
		if answers[id] != "public" {
			return nil, inputErrorf("allowlist %q: only a port answered \"public\" takes one", id)
		}
	}
	return answers, nil
}

// answer is the selected option of a choice item, or "" for the plan of the
// defaults.
func (pl *planner) answer(service, field string) string {
	return pl.answers["services."+service+"."+field]
}

// resolving reports whether a selection is being planned, not the offer.
func (pl *planner) resolving() bool { return pl.answers != nil }

func build(p *types.Project, in Input, role string, f Facts, answers map[string]string) (*Plan, error) {
	raw, err := rawDocuments(in.Compose)
	if err != nil {
		return nil, inputErrorf("failed to parse %s: %v", composeFile, err)
	}
	pl := &planner{
		p: p, in: in, admin: role == roleAdmin, facts: f, raw: raw,
		plan: &Plan{
			ProjectName:       p.Name,
			AvailableProfiles: []string{},
			Services:          []PlannedService{},
			Volumes:           []PlannedVolume{},
			Items:             []PlanItem{},
		},
		names:         slices.Sorted(maps.Keys(p.Services)),
		services:      map[string]*state{},
		usedHostPorts: map[string]string{},
		budget:        newBudget(),
		aliases:       map[string]bool{},
		envFiles:      map[string]parsedEnv{},
		strings:       map[string]stringVariables{},
		files:         map[string]string{},
		answers:       answers,
	}

	for _, key := range slices.Sorted(maps.Keys(in.Files)) {
		if clean := path.Clean(key); pl.files[clean] == "" {
			pl.files[clean] = in.Files[key]
		}
	}
	pl.projectItems()
	for _, name := range pl.names {
		svc := p.Services[name]
		st := &state{svc: svc, include: true, app: newApp(name)}
		pl.services[name] = st
	}
	// What a service IS depends on other services, so that is settled first.
	pl.relations()
	pl.assignNames()
	for _, name := range pl.names {
		pl.service(name, pl.services[name])
		if pl.failed != nil {
			return nil, pl.failed
		}
	}
	pl.sharedMounts()
	pl.dependencies()
	pl.jobs()
	pl.sharedNetworks()
	pl.publishedPorts()
	pl.aliasReferences()

	for _, name := range pl.names {
		st := pl.services[name]
		kind := KindApplication
		if st.managed {
			kind = KindDatabase
		}
		pl.plan.Services = append(pl.plan.Services, PlannedService{
			Name: name, Include: st.include, Kind: kind, App: st.app, DatabaseOffer: st.offer,
		})
	}
	pl.plan.finish()
	if pl.failed != nil {
		return nil, pl.failed
	}
	if pl.budget.exceeded {
		return nil, inputErrorf("%s", errTooLarge)
	}
	return pl.plan, nil
}

func newApp(name string) *PlannedApp {
	return &PlannedApp{
		Name: name, NetworkAlias: name,
		Env: []PlannedEnvVar{}, Volumes: []PlannedVolumeMount{}, HostMounts: []PlannedHostMount{}, FileMounts: []PlannedFileMount{},
		Ports: []appports.Port{}, Domains: []PlannedDomain{}, Capabilities: []string{}, Devices: []string{},
		Dependencies: []PlannedDependency{}, RunMode: depwait.RunModeService, Replicas: 1, ContainerCaps: "standard",
	}
}

// charge counts what the plan is growing by and reports whether to go on.
func (pl *planner) charge(n int) bool {
	pl.content += n
	if pl.content > maxExpandedBytes && pl.failed == nil {
		pl.failed = inputErrorf("%s", errTooLarge)
	}
	return pl.failed == nil
}

func itoa(n int) string { return strconv.Itoa(n) }

// add appends an item for a service; field is also the tail of the id.
func (pl *planner) add(service, field, status, message string) *PlanItem {
	id := field
	if service != "" {
		id = "services." + service + "." + field
	}
	name := field
	if i := strings.IndexAny(name, ".["); i > 0 {
		name = name[:i]
	}
	item := PlanItem{ID: id, Service: service, Field: name, Status: status, Message: message}
	// Every path to a large plan ends in items, so they are charged here too.
	if !pl.charge(len(id) + len(message) + mountOverhead) {
		return &item // planning is abandoned; do not keep it
	}
	pl.plan.Items = append(pl.plan.Items, item)
	return &pl.plan.Items[len(pl.plan.Items)-1]
}

func (pl *planner) mapped(service, field, format string, args ...any) *PlanItem {
	return pl.add(service, field, StatusMapped, fmt.Sprintf(format, args...))
}

func (pl *planner) warn(service, field, format string, args ...any) *PlanItem {
	return pl.add(service, field, StatusWarning, fmt.Sprintf(format, args...))
}

func (pl *planner) refuse(service, field, format string, args ...any) *PlanItem {
	return pl.add(service, field, StatusRefused, fmt.Sprintf(format, args...))
}

func (pl *planner) choice(service, field, message string, options ...PlanOption) *PlanItem {
	it := pl.add(service, field, StatusChoice, message)
	it.Options = options
	return it
}

// projectItems covers the parts of the file that belong to no one service.
func (pl *planner) projectItems() {
	profiles := map[string]bool{}
	for _, set := range []types.Services{pl.p.Services, pl.p.DisabledServices} {
		for _, s := range set {
			for _, p := range s.Profiles {
				profiles[p] = true
			}
		}
	}
	pl.plan.AvailableProfiles = append(pl.plan.AvailableProfiles, slices.Sorted(maps.Keys(profiles))...)
	for _, name := range slices.Sorted(maps.Keys(pl.p.DisabledServices)) {
		s := pl.p.DisabledServices[name]
		pl.warn("", "services."+name+".profiles", "service %q is left out: it belongs to the profile %s, which is not selected",
			name, strings.Join(s.Profiles, ", "))
	}
	for _, doc := range pl.raw {
		if _, ok := doc["models"]; ok {
			pl.warn("", "models", "`models` is not supported and is ignored")
			break
		}
	}
	pl.unsetVariables()
}

// emptyDefault matches ${NAME:-} and ${NAME-}: an empty default the user wrote.
var emptyDefault = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*):?-\}`)

// unset returns the variables value refers to that nothing gives a value.
func (pl *planner) unset(value any) []string {
	found := map[string]bool{}
	explicit := map[string]bool{}
	var walk func(any)
	walk = func(node any) {
		switch v := node.(type) {
		case string:
			s := pl.variablesIn(v)
			for _, name := range s.plain {
				found[name] = true
			}
			for _, name := range s.emptied {
				explicit[name] = true
			}
		case []any:
			for _, item := range v {
				walk(item)
			}
		case map[string]any:
			for _, item := range v {
				walk(item)
			}
		}
	}
	walk(value)
	var out []string
	for _, name := range slices.Sorted(maps.Keys(found)) {
		if _, ok := pl.p.Environment[name]; !ok && !explicit[name] {
			out = append(out, name)
		}
	}
	return out
}

// stringVariables are the variables one string names: those with no fallback,
// and those explicitly allowed to be empty (`${X:-}`).
type stringVariables struct{ plain, emptied []string }

// variablesIn is the one place the planner runs the template engine over raw
// text, so it is where that is charged. Each distinct string is read once.
func (pl *planner) variablesIn(s string) stringVariables {
	if !strings.Contains(s, "$") {
		return stringVariables{}
	}
	out, ok := pl.strings[s]
	if ok {
		return out
	}
	if !pl.budget.template(s) {
		pl.failed = inputErrorf("%s", errTooLarge)
		return out
	}
	out = parseVariables(s)
	pl.strings[s] = out
	return out
}

// parseVariables reads one string. The caller charges the budget for it.
func parseVariables(s string) stringVariables {
	var out stringVariables
	for name, v := range template.ExtractVariables(map[string]any{"v": s}, template.DefaultPattern) {
		if v.DefaultValue == "" && v.PresenceValue == "" && !v.Required {
			out.plain = append(out.plain, name)
		}
	}
	for _, m := range emptyDefault.FindAllStringSubmatch(s, -1) {
		out.emptied = append(out.emptied, m[1])
	}
	return out
}

func (pl *planner) unsetVariables() {
	seen := map[string]bool{}
	for _, doc := range pl.raw {
		for _, name := range pl.unset(doc) {
			seen[name] = true
		}
	}
	for _, name := range slices.Sorted(maps.Keys(seen)) {
		pl.warn("", "variables."+name, "the variable %s is not set in your .env, so it was left empty", name)
	}
}

// rawValues returns what the file literally says for one key of a service,
// following `extends` within the file.
func (pl *planner) rawValues(service, key string) []any {
	var out []any
	seen := map[string]bool{}
	for service != "" && !seen[service] {
		seen[service] = true
		next := ""
		for _, doc := range pl.raw {
			services, _ := doc["services"].(map[string]any)
			svc, _ := services[service].(map[string]any)
			if v, ok := svc[key]; ok {
				out = append(out, v)
			}
			switch ext := svc["extends"].(type) {
			case string:
				next = ext
			case map[string]any:
				next, _ = ext["service"].(string)
			}
		}
		service = next
	}
	return out
}

// service plans everything that belongs to one service alone.
func (pl *planner) service(name string, st *state) {
	include := pl.choice(name, "include", fmt.Sprintf("import the service %q", name),
		PlanOption{ID: "include", Label: "Import it", Default: true},
		PlanOption{ID: "leave_out", Label: "Leave it out"})
	if isProxy(st.svc) {
		st.include = false
		include.Options[0].Default, include.Options[1].Default = false, true
		pl.warn(name, "proxy", "Belune is the reverse proxy; its domains replace this service")
	}
	if a := pl.answer(name, "include"); a != "" {
		st.include = a == "include"
	}
	pl.image(name, st)
	pl.databaseOffer(name, st)
	pl.commandItems(name, st)
	pl.environment(name, st)
	pl.resources(name, st)
	pl.runtimeSettings(name, st)
	pl.security(name, st)
	pl.volumes(name, st)
	pl.secretsAndConfigs(name, st)
	pl.ports(name, st)
	pl.domains(name, st)
	pl.healthCheck(name, st)
	pl.network(name, st)
	pl.replicas(name, st)
	pl.restart(name, st)
	pl.ignored(name, st)
}

// commandItems carries command and entrypoint as argument lists. It assumes an
// application can be given an argv; without that support this is the one status to
// change.
func (pl *planner) commandItems(name string, st *state) {
	// Only the container can carry these: a managed database offer is off when set.
	if st.svc.Entrypoint != nil {
		st.app.Entrypoint = append([]string{}, st.svc.Entrypoint...)
		pl.mapped(name, "entrypoint", "the image's entrypoint is replaced, as an argument list")
	}
	if st.svc.Command != nil {
		st.app.Command = append([]string{}, st.svc.Command...)
		pl.mapped(name, "command", "passed to the entrypoint as an argument list")
	}
}

// publishedPorts validates each application's final list with the API's own
// validator, after children's ports have moved to their parents.
func (pl *planner) publishedPorts() {
	for _, name := range pl.names {
		st := pl.services[name]
		if len(st.app.Ports) == 0 {
			continue
		}
		slices.SortStableFunc(st.app.Ports, func(a, b appports.Port) int {
			return cmp.Or(cmp.Compare(a.Protocol, b.Protocol), cmp.Compare(a.HostPort, b.HostPort))
		})
		ports, err := appports.Validate(st.app.Ports)
		if err != nil {
			pl.refuse(name, "ports", "%s", err).When = whenFor(st)
			st.app.Ports = []appports.Port{}
			continue
		}
		st.app.Ports = ports
	}
}

// whenFor limits an app-only item to the container when the service is planned as a
// managed database, which would carry none of it.
func whenFor(st *state) string {
	if st.managed {
		return whenContainer
	}
	return ""
}

// ignored warns about every set key that nothing else handles.
func (pl *planner) ignored(name string, st *state) {
	v := reflect.ValueOf(st.svc)
	for _, field := range slices.Sorted(maps.Keys(warnedFields)) {
		f := v.FieldByName(field)
		if !f.IsValid() || f.IsZero() {
			continue
		}
		if (f.Kind() == reflect.Slice || f.Kind() == reflect.Map) && f.Len() == 0 {
			continue
		}
		key := yamlKey(field)
		message, ok := warnedMessages[field]
		if !ok {
			message = "`" + key + "` is not supported and is ignored"
		}
		pl.warn(name, key, "%s", message)
	}
}

func yamlKey(goField string) string {
	f, ok := reflect.TypeOf(types.ServiceConfig{}).FieldByName(goField)
	if !ok {
		return goField
	}
	key, _, _ := strings.Cut(f.Tag.Get("yaml"), ",")
	return key
}

// handledFields are the ServiceConfig fields some part of the planner reads.
// Together with warnedFields they must cover every field: a compose-go upgrade that
// adds one turns TestEveryServiceFieldIsAccountedFor red.
var handledFields = map[string]bool{
	"Name": true, "Profiles": true, "Extends": true, "Extensions": true, "CustomLabels": true,
	"Image": true, "Build": true, "Command": true, "Entrypoint": true,
	"Environment": true, "EnvFiles": true,
	"Ports": true, "Expose": true, "Labels": true,
	"Volumes": true, "VolumesFrom": true, "Tmpfs": true, "Secrets": true, "Configs": true,
	"ShmSize": true, "User": true, "Init": true, "WorkingDir": true, "StopSignal": true,
	"StopGracePeriod": true, "Ulimits": true, "ExtraHosts": true,
	"HealthCheck": true, "DependsOn": true,
	"NetworkMode": true, "Networks": true, "Links": true,
	"CapAdd": true, "CapDrop": true, "Devices": true, "DeviceCgroupRules": true,
	"SecurityOpt": true, "Sysctls": true, "Privileged": true, "Pid": true, "Ipc": true,
	"UserNSMode": true, "Uts": true, "Cgroup": true, "Runtime": true, "Gpus": true,
	"UseAPISocket": true, "Provider": true, "ReadOnly": true,
	"Deploy": true, "CPUS": true, "MemLimit": true, "Scale": true, "Restart": true,
}

// warnedFields are ignored with a warning naming them.
var warnedFields = map[string]bool{
	"Annotations": true, "Attach": true, "BlkioConfig": true, "CgroupParent": true,
	"ContainerName": true, "CPUCount": true, "CPUPercent": true, "CPUPeriod": true,
	"CPUQuota": true, "CPURTPeriod": true, "CPURTRuntime": true, "CPUSet": true,
	"CPUShares": true, "CredentialSpec": true, "Develop": true, "DNS": true, "DNSOpts": true,
	"DNSSearch": true, "DomainName": true, "Dockerfile": true, "ExternalLinks": true,
	"GroupAdd": true, "Hostname": true, "Isolation": true, "LabelFiles": true,
	"Logging": true, "LogDriver": true, "LogOpt": true, "MemReservation": true,
	"MemSwapLimit": true, "MemSwappiness": true, "MacAddress": true, "Models": true,
	"Net": true, "OomKillDisable": true, "OomScoreAdj": true, "PidsLimit": true,
	"Platform": true, "PreStart": true, "PostStart": true, "PreStop": true,
	"PullPolicy": true, "PullRefreshAfter": true, "StorageOpt": true, "StdinOpen": true,
	"Tty": true, "Umask": true, "VolumeDriver": true,
}

var warnedMessages = map[string]string{
	"ContainerName": "`container_name` is ignored: Belune names containers itself, and other services reach this one by its service name",
	"Hostname":      "`hostname` is ignored: other services reach this one by its service name",
	"LabelFiles":    "`label_file` is not read and its labels are not applied",
	"PreStart":      "`pre_start` hooks do not run",
	"PostStart":     "`post_start` hooks do not run",
	"PreStop":       "`pre_stop` hooks do not run",
	"GroupAdd":      "`group_add` is ignored: the process gets no extra groups",
}
