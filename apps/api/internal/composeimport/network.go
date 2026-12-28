package composeimport

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/compose-spec/compose-go/v2/types"

	"github.com/belune-hq/belune/internal/depwait"
	"github.com/belune-hq/belune/internal/netshare"
	"github.com/belune-hq/belune/internal/store/generated"
)

// relations settles what each service is to the others: network parent and child,
// and job.
func (pl *planner) relations() {
	for _, name := range pl.names {
		st := pl.services[name]
		if parent, ok := strings.CutPrefix(st.svc.NetworkMode, types.ServicePrefix); ok {
			st.parent = parent
			if p := pl.services[parent]; p != nil {
				p.children = append(p.children, name)
			}
		}
		for target, dep := range st.svc.DependsOn {
			if t := pl.services[target]; t != nil && dep.Condition == types.ServiceConditionCompletedSuccessfully {
				t.job = true
			}
		}
	}
}

// network covers network_mode, networks and links. The parent rules that need the
// planned ports and domains are in sharedNetworks.
func (pl *planner) network(name string, st *state) {
	svc := st.svc
	deny := func(field, format string, args ...any) *PlanItem {
		it := pl.refuse(name, field, format, args...)
		it.When = whenFor(st)
		return it
	}
	switch mode := svc.NetworkMode; {
	case mode == "" || st.parent != "":
	case mode == "bridge" || mode == "default":
		pl.warn(name, "network_mode", "`network_mode: %s` is ignored: every application joins the project network", mode)
	case mode == "host" || mode == "none" || strings.HasPrefix(mode, "container:"):
		advice := "to share another service's network, use `network_mode: service:<name>` with a service in this file"
		switch mode {
		case "host":
			advice = "publish the ports the service needs instead"
		case "none":
			advice = "remove it, or the service would have no network at all"
		}
		deny("network_mode", "`network_mode: %s` is not supported: %s", mode, advice)
	default:
		pl.warn(name, "network_mode", "`network_mode: %s` is ignored: every application joins the project network", mode)
	}

	custom := false
	for _, key := range slices.Sorted(maps.Keys(svc.Networks)) {
		decl := pl.p.Networks[key]
		if bool(decl.External) {
			deny("networks."+key, "joining the external network %q is not supported", decl.Name)
			continue
		}
		config := svc.Networks[key]
		if key != "default" {
			custom = true
		}
		if config == nil {
			continue
		}
		if len(config.Aliases) > 0 {
			pl.warn(name, "networks."+key+".aliases", "the network aliases %s are ignored: other services use the service name",
				strings.Join(config.Aliases, ", "))
		}
		if config.Ipv4Address != "" || config.Ipv6Address != "" || config.MacAddress != "" {
			pl.warn(name, "networks."+key+".address", "fixed network addresses are ignored")
		}
	}
	if custom {
		pl.warn(name, "networks", "custom networks are not created: every application joins the one project network")
	}

	for i, link := range svc.Links {
		target, alias, _ := strings.Cut(link, ":")
		field := fmt.Sprintf("links[%d]", i)
		t := pl.services[target]
		switch {
		case alias == "" || alias == target:
			pl.warn(name, field, "`links` is not needed: services already reach each other by name")
		case t != nil && t.app.NetworkAlias == strings.ToLower(target) && pl.aliasFree(alias) && len(pl.referencedBy(target)) == 0:
			pl.setAlias(target, t, alias)
			pl.warn(name, field, "`links` is not supported; %s is reachable as %q instead of its own name", target, alias)
		default:
			pl.warn(name, field, "the link alias %q is ignored: %s has one network name", alias, target)
		}
	}
}

// dependencies maps depends_on and refuses cycles.
func (pl *planner) dependencies() {
	edges := map[string][]string{}
	for _, name := range pl.names {
		st := pl.services[name]
		managed := st.managed
		if st.parent != "" && pl.services[st.parent] != nil {
			edges[name] = append(edges[name], st.parent)
		}
		explicit := map[string]map[string]any{}
		for _, raw := range pl.rawValues(name, "depends_on") {
			m, _ := raw.(map[string]any)
			for target, v := range m {
				explicit[target], _ = v.(map[string]any)
			}
		}
		for _, target := range slices.Sorted(maps.Keys(st.svc.DependsOn)) {
			dep := st.svc.DependsOn[target]
			field := "depends_on." + target
			t := pl.services[target]
			switch {
			case target == st.parent:
				// A missing parent is already refused once, under network_mode.
				switch {
				case t == nil:
				// The implicit wait on a parent is only for it to be running, so
				// healthy has to be a stored dependency.
				case t.include && dep.Condition == types.ServiceConditionHealthy:
					st.app.Dependencies = append(st.app.Dependencies,
						PlannedDependency{Name: t.app.Name, Kind: depwait.KindApplication, Condition: depwait.ConditionReady})
					pl.mapped(name, field, "its deploy waits for %s, whose network it shares, to be %s", target, depwait.ConditionReady).When = whenFor(st)
				default:
					pl.mapped(name, field, "it waits for %s, whose network it shares", target)
				}
				continue
			case managed:
				pl.warn(name, field, "a managed database waits for nothing").When = whenDatabase
				continue
			case t == nil && !dep.Required:
				pl.warn(name, field, "%s is not part of this import, and is not required", target)
				continue
			case t == nil:
				pl.refuse(name, field, "it depends on %s, which is not part of this import (missing, or in a profile that is not selected)", target)
				continue
			}
			if !t.include {
				pl.warn(name, field, "it does not wait for %s, which is left out", target)
				continue
			}
			kind, mode := depwait.KindApplication, depwait.RunModeService
			if t.managed {
				kind = depwait.KindDatabase
			} else if t.job {
				mode = depwait.RunModeJob
			}
			condition := depwait.ConditionFor(kind, mode)
			st.app.Dependencies = append(st.app.Dependencies, PlannedDependency{Name: t.app.Name, Kind: kind, Condition: condition})
			edges[name] = append(edges[name], target)
			pl.mapped(name, field, "its deploy waits for %s to be %s", target, condition).When = whenFor(st)

			if written := explicit[target]; written != nil {
				if required, ok := written["required"].(bool); ok && !required {
					pl.warn(name, field+".required", "`required: false` is ignored: the deploy waits for %s", target)
				}
				if restart, ok := written["restart"].(bool); ok && restart {
					pl.warn(name, field+".restart", "`restart: true` is ignored: %s restarting does not restart this service", target)
				}
			}
			if kind != depwait.KindApplication {
				continue
			}
			checked := hasHealthCheck(t.svc)
			switch {
			case dep.Condition == types.ServiceConditionStarted && condition == depwait.ConditionCompleted:
				pl.warn(name, field+".condition", "%s is a job, so this waits for it to finish, not only to start", target)
			case dep.Condition == types.ServiceConditionStarted && checked:
				pl.warn(name, field+".condition", "%s has a health check, so this waits for it to be healthy, not only started", target)
			case dep.Condition == types.ServiceConditionHealthy && !checked:
				pl.warn(name, field+".condition", "%s has no health check in the file, so this waits only for it to be running", target)
			}
		}
		if len(st.app.Dependencies) > depwait.MaxDependencies {
			pl.refuse(name, "depends_on", "at most %d dependencies", depwait.MaxDependencies).When = whenFor(st)
		}
	}
	for _, cycle := range cycles(pl.names, edges) {
		message := "dependency cycle: " + depwait.FormatCycle(cycle)
		members := cycle[:len(cycle)-1]
		for _, name := range members {
			it := pl.refuse(name, "depends_on.cycle", "%s", message)
			it.With = slices.DeleteFunc(slices.Sorted(slices.Values(members)), func(s string) bool { return s == name })
		}
	}
}

// cycles finds one cycle in each separate tangle of the graph.
func cycles(nodes []string, edges map[string][]string) [][]string {
	var out [][]string
	remaining := slices.Clone(nodes)
	for {
		c := depwait.FindCycle(remaining, edges)
		if c == nil {
			return out
		}
		out = append(out, c)
		gone := func(s string) bool { return slices.Contains(c, s) }
		remaining = slices.DeleteFunc(remaining, gone)
		next := map[string][]string{}
		for from, to := range edges {
			if !gone(from) {
				next[from] = slices.DeleteFunc(slices.Clone(to), gone)
			}
		}
		edges = next
	}
}

// jobs turns the targets of service_completed_successfully into jobs, refusing
// with the wording SetRunMode uses.
func (pl *planner) jobs() {
	for _, name := range pl.names {
		st := pl.services[name]
		if !st.job {
			continue
		}
		var reasons []string
		if n := len(st.app.Domains); n > 0 {
			reasons = append(reasons, depwait.JobBlockedByDomains(n))
		}
		if st.publishable > 0 {
			reasons = append(reasons, depwait.JobBlockedByPorts(st.publishable))
		}
		if n := replicas(st.svc); n != 1 {
			reasons = append(reasons, depwait.JobBlockedByReplicas("web", n))
		}
		if st.parent != "" || len(st.children) > 0 {
			reasons = append(reasons, depwait.JobBlockedBySharedNetwork)
		}
		if len(reasons) > 0 {
			pl.refuse(name, "run_mode", "%s", depwait.JobBlockedMessage(reasons))
			continue
		}
		st.app.RunMode = depwait.RunModeJob
		pl.mapped(name, "run_mode", "it runs once on each deploy, as a job")
	}
}

// sharedNetworks applies the network sharing rules once ports and domains are
// planned.
func (pl *planner) sharedNetworks() {
	for _, name := range pl.names {
		st := pl.services[name]
		if st.parent == "" {
			continue
		}
		parent := pl.services[st.parent]
		if parent == nil || st.parent == name {
			pl.refuse(name, "network_mode", "%s must be part of this import for this service to share its network", st.parent)
			continue
		}
		if parent.parent != "" {
			pl.refuse(name, "network_mode", "%s itself runs inside %s's network; only one level is supported", st.parent, parent.parent).With = []string{st.parent}
			continue
		}
		pl.refuse(name, "network_mode.parent_left_out",
			"%s must be included: this service runs inside its network", st.parent).Without = []string{st.parent}
		if len(st.app.RuntimeSettings.ExtraHosts) > 0 {
			pl.refuse(name, "extra_hosts.shared_network", "%s has extra hosts, which Docker refuses on a shared network", name).With = []string{st.parent}
		}
		app := st.parent
		st.app.NetworkParent = &app
		pl.mapped(name, "network_mode", "it runs inside %s's network", st.parent)
	}
	for _, name := range pl.names {
		st := pl.services[name]
		if len(st.children) == 0 {
			continue
		}
		group := netshare.Group{Parent: member(st.app)}
		// The services behind group.Children, in the same order.
		var services []string
		for _, child := range st.children {
			if pl.resolving() && !pl.services[child].include {
				continue
			}
			group.Children = append(group.Children, member(pl.services[child].app))
			services = append(services, child)
		}
		for i, collision := range group.Conflicts() {
			it := pl.refuse(name, fmt.Sprintf("network_ports[%d]", i), "%s", collision.Message)
			for _, child := range collision.Children {
				it.With = append(it.With, services[child])
			}
		}
	}
}

// member is the planned application in the shape the collision rule reads.
func member(app *PlannedApp) netshare.Member {
	port := func(p int) pgtype.Int4 { return pgtype.Int4{Int32: int32(p), Valid: p > 0} }
	m := netshare.Member{App: generated.Application{Name: app.Name, ContainerPort: port(app.ContainerPort)}}
	for _, d := range app.Domains {
		m.Domains = append(m.Domains, generated.Domain{Hostname: d.Hostname, ContainerPort: port(d.Port)})
	}
	return m
}
