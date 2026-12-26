package composeimport

import (
	"fmt"
	"maps"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/compose-spec/compose-go/v2/types"

	"github.com/belune-hq/belune/internal/appports"
	"github.com/belune-hq/belune/internal/appvalidate"
)

// labels merges a service's labels with its deploy labels.
func labels(svc types.ServiceConfig) map[string]string {
	out := map[string]string{}
	if svc.Deploy != nil {
		maps.Copy(out, svc.Deploy.Labels)
	}
	maps.Copy(out, svc.Labels)
	return out
}

var (
	traefikRule = regexp.MustCompile(`^traefik\.http\.routers\.[^.]+\.rule$`)
	traefikPort = regexp.MustCompile(`^traefik\.http\.services\.[^.]+\.loadbalancer\.server\.port$`)
	hostCall    = regexp.MustCompile(`Host\(([^)]*)\)`)
	quoted      = regexp.MustCompile("[`\"']([^`\"']*)[`\"']")
)

func labelPort(svc types.ServiceConfig) int {
	l := labels(svc)
	for _, key := range slices.Sorted(maps.Keys(l)) {
		if traefikPort.MatchString(key) {
			if n, err := strconv.Atoi(l[key]); err == nil && n > 0 && n <= 65535 {
				return n
			}
		}
	}
	return 0
}

// publish is one published port of a service.
type publish struct {
	protocol, hostIP string
	target           int
	host             int // 0 = compose picks one
	index            int
	isRange          bool
}

func published(svc types.ServiceConfig) []publish {
	var out []publish
	seen := map[string]bool{}
	for i, p := range svc.Ports {
		proto := strings.ToLower(p.Protocol)
		if proto == "" {
			proto = appports.ProtocolTCP
		}
		first, _, isRange := strings.Cut(p.Published, "-")
		host, _ := strconv.Atoi(first)
		// The same mapping on IPv4 and IPv6 is one port here.
		key := fmt.Sprintf("%s/%d/%d", proto, host, p.Target)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, publish{protocol: proto, hostIP: p.HostIP, target: int(p.Target), host: host, index: i, isRange: isRange})
	}
	return out
}

func loopback(ip string) bool { return strings.HasPrefix(ip, "127.") || ip == "::1" }

var reservedPorts = map[int]bool{22: true, 80: true, 443: true}

// taken says why a host port cannot be published, or "".
func (pl *planner) taken(proto string, host int) string {
	key := fmt.Sprintf("%s/%d", proto, host)
	switch {
	case reservedPorts[host]:
		return fmt.Sprintf("host port %d is reserved by the server", host)
	case pl.facts.HostPorts[key] != "":
		return fmt.Sprintf("%s is already published by another application", key)
	case pl.usedHostPorts[key] != "":
		return fmt.Sprintf("%s is also published by %s", key, pl.usedHostPorts[key])
	}
	return ""
}

// freePort suggests a host port near one that is taken.
func (pl *planner) freePort(proto string, host int) int {
	next := host + 8000
	if next > 65535 {
		next = 10000
	}
	for pl.taken(proto, next) != "" {
		next++
	}
	return next
}

func (pl *planner) ports(name string, st *state) {
	svc := st.svc
	all := published(svc)
	tcp := map[int]bool{}
	for _, p := range all {
		if p.protocol == appports.ProtocolTCP && p.host != 0 {
			tcp[p.target] = true
		}
	}
	// The HTTP port: the one Traefik names, else the only published TCP port.
	http := labelPort(svc)
	if http == 0 && len(tcp) == 1 {
		http = slices.Collect(maps.Keys(tcp))[0]
	}
	if st.job {
		http = 0
	}
	st.app.ContainerPort = http
	// A label states the HTTP port whatever is done with the publication.
	labelled := http != 0 && http == labelPort(svc)

	// The parent publishes for a network child.
	owner := st
	if st.parent != "" {
		if parent := pl.services[st.parent]; parent != nil {
			owner = parent
		}
	}

	httpItem := false
	count := 0
	for _, p := range all {
		field := fmt.Sprintf("ports[%d]", p.index)
		deny := func(format string, args ...any) *PlanItem {
			it := pl.refuse(name, field, format, args...)
			it.When = whenFor(st)
			return it
		}
		if p.protocol != appports.ProtocolTCP && p.protocol != appports.ProtocolUDP {
			deny("the protocol %q is not supported", p.protocol)
			continue
		}
		isTCP := p.protocol == appports.ProtocolTCP
		isHTTP := isTCP && p.target == http && !httpItem
		if p.host == 0 && !isHTTP {
			pl.warn(name, field, "port %d is published on a random host port in Compose; here it is only reachable inside the project network", p.target)
			continue
		}
		if p.host != 0 {
			st.publishable++
		}
		if p.isRange {
			pl.warn(name, field+".range", "only the first host port of the range is used for container port %d", p.target)
		}
		if isHTTP {
			httpItem = true
			options := []PlanOption{{ID: "http", Label: "HTTP: domains route to it", Default: true}}
			if pl.admin {
				host := p.host
				if host == 0 || pl.taken(p.protocol, host) != "" {
					host = pl.freePort(p.protocol, max(host, p.target))
				}
				options = append(options,
					PlanOption{ID: "local", Label: fmt.Sprintf("Publish on 127.0.0.1:%d", host), HostPort: host},
					PlanOption{ID: "public", Label: fmt.Sprintf("Publish on port %d to an allowlist", host), HostPort: host})
			}
			options = append(options, PlanOption{ID: "skip", Label: "Leave it unpublished"})
			pl.choice(name, field, fmt.Sprintf("container port %d is the HTTP port", p.target), options...).When = whenFor(st)
			switch answer := pl.answer(name, field); answer {
			case "local", "public":
				chosen := options[slices.IndexFunc(options, func(o PlanOption) bool { return o.ID == answer })]
				if !labelled {
					st.app.ContainerPort = 0
				}
				pl.publishOn(owner, st, appports.Port{Protocol: p.protocol, HostPort: chosen.HostPort, ContainerPort: p.target, AllowCIDRs: []string{}},
					answer, "services."+name+"."+field)
			case "skip":
				if !labelled {
					st.app.ContainerPort = 0
				}
				if p.host != 0 {
					st.publishable--
				}
			}
			continue
		}

		// Anything else is published on the host, which only an admin may do.
		asHTTP := isTCP && http == 0 && !st.job
		if !pl.admin {
			if asHTTP {
				it := pl.choice(name, field,
					fmt.Sprintf("container port %d is not published unless you make it the HTTP port; publishing a TCP/UDP port needs an admin", p.target),
					PlanOption{ID: "http", Label: "HTTP: domains route to it"},
					PlanOption{ID: "skip", Label: "Leave it unpublished", Default: true})
				it.When = whenFor(st)
				switch pl.answer(name, field) {
				case "http":
					pl.makeHTTP(name, st, field, p.target)
				case "skip":
					st.publishable--
				}
				continue
			}
			deny("an admin must publish %s port %d", p.protocol, p.host).AdminOnly = true
			continue
		}

		count++
		if count > appports.MaxPorts {
			if count == appports.MaxPorts+1 {
				deny("at most %d ports per application", appports.MaxPorts)
			}
			continue
		}
		host, reason := p.host, pl.taken(p.protocol, p.host)
		if reason != "" {
			host = pl.freePort(p.protocol, p.host)
		}
		local := reason == "" && loopback(p.hostIP)
		port := appports.Port{Protocol: p.protocol, HostPort: host, ContainerPort: p.target, Access: appports.AccessLocal, AllowCIDRs: []string{}}
		if _, err := appports.Validate([]appports.Port{port}); err != nil {
			deny("%s", err)
			continue
		}
		pl.usedHostPorts[fmt.Sprintf("%s/%d", p.protocol, host)] = name

		options := []PlanOption{
			{ID: "local", Label: fmt.Sprintf("Publish on 127.0.0.1:%d", host), Default: true, HostPort: host},
			{ID: "public", Label: fmt.Sprintf("Publish on port %d to an allowlist", host), HostPort: host},
		}
		if asHTTP {
			options = append(options, PlanOption{ID: "http", Label: "HTTP: domains route to it"})
		}
		options = append(options, PlanOption{ID: "skip", Label: "Leave it unpublished"})

		var it *PlanItem
		switch {
		case st.parent != "":
			it = pl.choice(name, field, fmt.Sprintf("%s publishes %s/%d for this service, which shares its network", st.parent, p.protocol, host),
				PlanOption{ID: "move", Label: "Publish it on " + st.parent, Default: true, HostPort: host},
				PlanOption{ID: "skip", Label: "Leave it unpublished"})
		case local && st.app.Name != "":
			it = pl.mapped(name, field, "%s/%d is published on 127.0.0.1 only", p.protocol, host)
		case reason != "":
			it = pl.choice(name, field, fmt.Sprintf("%s; publish container port %d on %d instead", reason, p.target, host), options...)
		default:
			message := fmt.Sprintf("publish %s/%d: on this server only, or to an allowlist", p.protocol, host)
			if p.hostIP != "" && p.hostIP != "0.0.0.0" && p.hostIP != "::" {
				message += "; binding to " + p.hostIP + " alone is not supported"
			}
			it = pl.choice(name, field, message, options...)
		}
		it.AdminOnly, it.When = true, whenFor(st)
		switch answer := pl.answer(name, field); answer {
		case "":
			// The plan of the defaults, and a loopback port that is no choice.
			owner.app.Ports = append(owner.app.Ports, port)
		case "local", "move", "public":
			access := appports.AccessLocal
			if answer == "public" {
				access = appports.AccessPublic
			}
			pl.publishOn(owner, st, port, access, "services."+name+"."+field)
		case "http":
			pl.makeHTTP(name, st, field, p.target)
			st.publishable--
		case "skip":
			st.publishable--
		}
	}

	if http != 0 && !httpItem {
		pl.mapped(name, "container_port", "container port %d is the HTTP port, as the Traefik label says", http)
	}
	if len(svc.Expose) > 0 {
		pl.mapped(name, "expose", "nothing to do: every port is reachable inside the project network")
	}
}

// publishOn adds a port to owner under a selection. A service that is left out
// must not publish through the parent it would have run inside.
func (pl *planner) publishOn(owner, st *state, port appports.Port, access, itemID string) {
	if owner != st && pl.resolving() && !st.include {
		return
	}
	port.Access = access
	if access == appports.AccessPublic {
		port.AllowCIDRs = append([]string{}, pl.in.Allowlists[itemID]...)
	}
	owner.app.Ports = append(owner.app.Ports, port)
}

// makeHTTP answers a port with "HTTP". An application has one HTTP port.
func (pl *planner) makeHTTP(name string, st *state, field string, target int) {
	if st.app.ContainerPort != 0 && st.app.ContainerPort != target {
		pl.refuse(name, field+".second_http", "only one port can be the HTTP port, and port %d already is", st.app.ContainerPort).When = whenFor(st)
		return
	}
	st.app.ContainerPort = target
}

// domains turns Traefik Host() rules into domains and warns about other labels.
func (pl *planner) domains(name string, st *state) {
	l := labels(st.svc)
	enabled := !strings.EqualFold(l["traefik.enable"], "false")
	other := false
	seen := map[string]bool{}
	for _, key := range slices.Sorted(maps.Keys(l)) {
		rule := l[key]
		if !traefikRule.MatchString(key) || !hostCall.MatchString(rule) {
			other = other || !traefikPort.MatchString(key)
			continue
		}
		if !enabled {
			continue
		}
		byPath := strings.Contains(rule, "Path")
		for _, call := range hostCall.FindAllStringSubmatch(rule, -1) {
			for _, m := range quoted.FindAllStringSubmatch(call[1], -1) {
				host := strings.ToLower(m[1])
				other = other || host == "" // an unset variable left nothing to add
				if len(seen) >= maxDomains {
					other = true
					break
				}
				if host == "" || seen[host] {
					continue
				}
				seen[host] = true
				field := "domains." + host
				if !appvalidate.HostnameRegex.MatchString(host) {
					pl.warn(name, field, "%q is not a valid hostname; add the domain after importing", host)
					continue
				}
				add := st.app.ContainerPort != 0 && !byPath
				message := "add the domain " + host + ", taken from the Traefik labels"
				if byPath {
					message += "; the rule also matches a path, which is not carried over"
				}
				if st.app.ContainerPort == 0 {
					message += "; choose the HTTP port first"
				}
				pl.choice(name, field, message,
					PlanOption{ID: "add", Label: "Add " + host, Default: add},
					PlanOption{ID: "skip", Label: "Do not add it", Default: !add}).When = whenFor(st)
				if a := pl.answer(name, field); a != "" {
					add = a == "add"
					if add && st.app.ContainerPort == 0 {
						pl.refuse(name, field+".no_port", "%s needs an HTTP port: choose one, or do not add the domain", host).When = whenFor(st)
						add = false
					}
				}
				if add {
					st.app.Domains = append(st.app.Domains, PlannedDomain{Hostname: host, Port: st.app.ContainerPort})
				}
			}
		}
	}
	if other {
		pl.warn(name, "labels", "labels are not applied")
	}
}

func seconds(d *types.Duration) int {
	if d == nil {
		return 0
	}
	return int(math.Ceil(time.Duration(*d).Seconds()))
}

func hasHealthCheck(svc types.ServiceConfig) bool {
	h := svc.HealthCheck
	return h != nil && !h.Disable && len(h.Test) > 0 && h.Test[0] != "NONE"
}

// shellQuote makes one word of an exec-form argument safe inside `sh -c`.
func shellQuote(s string) string {
	if s != "" && !strings.ContainsFunc(s, func(r rune) bool {
		return !strings.ContainsRune("-_./:=@%+,", r) && (r < '0' || r > '9') && (r < 'a' || r > 'z') && (r < 'A' || r > 'Z')
	}) {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func (pl *planner) healthCheck(name string, st *state) {
	h := st.svc.HealthCheck
	if h == nil {
		return
	}
	if h.Disable || (len(h.Test) > 0 && h.Test[0] == "NONE") {
		pl.mapped(name, "healthcheck", "no health check")
		return
	}
	if len(h.Test) == 0 {
		pl.warn(name, "healthcheck", "the health check sets only timings for the image's own check; they are ignored")
		return
	}
	var command string
	exec := false
	switch h.Test[0] {
	case "CMD-SHELL":
		command = strings.Join(h.Test[1:], " ")
	case "CMD":
		words := make([]string, 0, len(h.Test)-1)
		for _, w := range h.Test[1:] {
			words = append(words, shellQuote(w))
		}
		command, exec = strings.Join(words, " "), true
	default:
		command = strings.Join(h.Test, " ")
	}
	if command == "" {
		pl.refuse(name, "healthcheck", "a command health check needs a command").When = whenFor(st)
		return
	}
	check := &PlannedHealthCheck{
		Command: command, IntervalSeconds: seconds(h.Interval), TimeoutSeconds: seconds(h.Timeout),
		StartPeriodSeconds: seconds(h.StartPeriod),
	}
	if h.Retries != nil {
		check.Retries = int(*h.Retries)
	}
	st.app.HealthCheck = check
	pl.mapped(name, "healthcheck", "the health check command runs inside the container")
	if exec {
		pl.warn(name, "healthcheck.exec", "the health check now runs through `sh`, which the image must have")
	}
	if h.StartInterval != nil {
		pl.warn(name, "healthcheck.start_interval", "`start_interval` is ignored")
	}
}
