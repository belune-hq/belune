// Package portproxy builds the per-application layer-4 proxy container that serves an
// application's published TCP/UDP ports.
//
// The proxy is Belune's own Caddy image (the one the running Caddy uses, so the
// capability probe's answer about layer4 applies to it) on the application's project
// network, forwarding to the application's STABLE slug alias. Docker DNS resolves the
// alias per connection, so rolling deploys and replicas need no reconfiguration: both
// generations answer to it mid-roll.
package portproxy

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/netip"
	"strconv"
	"strings"

	"github.com/belune-hq/belune/internal/appports"
	"github.com/belune-hq/belune/internal/logcollector"
	"github.com/belune-hq/belune/internal/runtime"
)

// dockerNameMax is Docker's container-name limit.
const dockerNameMax = 255

const (
	// configEnv carries the rendered config into the container; no secrets are in it.
	configEnv = "BELUNE_L4_CONFIG"
	// MemoryLimit is small on purpose: the proxy only copies bytes.
	MemoryLimit = 64 << 20

	loopback = "127.0.0.1"
)

// ContainerName is the proxy's container name. The application slug is unique, so the
// name is too.
func ContainerName(appSlug string) (string, error) {
	n := appSlug + "-ports"
	if len(n) > dockerNameMax {
		return "", fmt.Errorf("the container name %q would be %d characters, over Docker's %d limit", n, len(n), dockerNameMax)
	}
	return n, nil
}

type (
	cfgRoot struct {
		Admin cfgAdmin `json:"admin"`
		Apps  cfgApps  `json:"apps"`
	}
	cfgAdmin struct {
		Disabled bool `json:"disabled"`
	}
	cfgApps struct {
		Layer4 cfgLayer4 `json:"layer4"`
	}
	cfgLayer4 struct {
		Servers map[string]cfgServer `json:"servers"`
	}
	cfgServer struct {
		Listen []string   `json:"listen"`
		Routes []cfgRoute `json:"routes"`
	}
	cfgRoute struct {
		Match  []cfgMatch  `json:"match,omitempty"`
		Handle []cfgHandle `json:"handle"`
	}
	cfgMatch struct {
		RemoteIP *cfgRemoteIP `json:"remote_ip,omitempty"`
		// Not is layer4's negation: a set of matchers that must NOT match.
		Not []cfgMatch `json:"not,omitempty"`
	}
	cfgRemoteIP struct {
		Ranges []string `json:"ranges"`
	}
	cfgHandle struct {
		Handler   string        `json:"handler"`
		Upstreams []cfgUpstream `json:"upstreams"`
	}
	cfgUpstream struct {
		Dial []string `json:"dial"`
	}
)

// RenderConfig renders the Caddy JSON for a validated port list: one layer4 server per
// port. A public port gets a remote_ip matcher carrying its allowlist; a local port
// gets none, because binding 127.0.0.1 is its control (loopback traffic reaches the
// proxy as the network gateway, so a matcher could never describe it).
//
// ⛔ Only call this with the output of appports.Validate: the allowlist is not
// re-checked here, and an empty one on a public port would render an open listener.
// That case is refused rather than rendered.
//
// gateways are the project network's gateway addresses. ⛔ Traffic Docker's userland
// proxy forwards (a client on this host's loopback, or an IPv6 client reaching an IPv4
// container) reaches the proxy FROM the gateway, so a restricted allowlist that happens
// to contain it (10.0.0.0/8, 172.16.0.0/12 and 192.168.0.0/16 all do, for some network)
// would admit clients it never named. Those routes carry a `not` guard on the gateway.
// An allowlist that already admits everyone (a /0) names every client, so it needs none.
func RenderConfig(appSlug string, ports []appports.Port, gateways []string) ([]byte, error) {
	servers := map[string]cfgServer{}
	for _, p := range ports {
		route := cfgRoute{Handle: []cfgHandle{{
			Handler: "proxy",
			// The network prefix on the upstream is what makes UDP forward as UDP.
			Upstreams: []cfgUpstream{{Dial: []string{fmt.Sprintf("%s/%s:%d", p.Protocol, appSlug, p.ContainerPort)}}},
		}}}
		if p.Access == appports.AccessPublic {
			if len(p.AllowCIDRs) == 0 {
				return nil, fmt.Errorf("%s/%d is public with an empty allowlist", p.Protocol, p.HostPort)
			}
			m := cfgMatch{RemoteIP: &cfgRemoteIP{Ranges: p.AllowCIDRs}}
			if len(gateways) > 0 && !admitsEveryone(p.AllowCIDRs) {
				m.Not = []cfgMatch{{RemoteIP: &cfgRemoteIP{Ranges: hostPrefixes(gateways)}}}
			}
			route.Match = []cfgMatch{m}
		}
		servers[fmt.Sprintf("%s-%d", p.Protocol, p.HostPort)] = cfgServer{
			// The container listens on the host port's number, so the published
			// mapping is N:N.
			Listen: []string{fmt.Sprintf("%s/:%d", p.Protocol, p.HostPort)},
			Routes: []cfgRoute{route},
		}
	}
	return json.Marshal(cfgRoot{
		Admin: cfgAdmin{Disabled: true},
		Apps:  cfgApps{Layer4: cfgLayer4{Servers: servers}},
	})
}

// admitsEveryone reports whether an allowlist contains a /0, which names every client.
func admitsEveryone(cidrs []string) bool {
	for _, c := range cidrs {
		if strings.HasSuffix(c, "/0") {
			return true
		}
	}
	return false
}

// hostPrefixes turns bare gateway addresses into /32 and /128 prefixes.
func hostPrefixes(addrs []string) []string {
	out := make([]string, 0, len(addrs))
	for _, a := range addrs {
		if addr, err := netip.ParseAddr(a); err == nil {
			out = append(out, netip.PrefixFrom(addr.Unmap(), addr.Unmap().BitLen()).String())
		}
	}
	return out
}

// Gateways returns the gateway addresses of a Docker network. ⛔ An error, not an empty
// list, when there are none: the caller must not build a proxy whose allowlist cannot be
// trusted.
func Gateways(ctx context.Context, rt runtime.ContainerRuntime, network string) ([]string, error) {
	nets, err := rt.ListNetworks(ctx)
	if err != nil {
		return nil, fmt.Errorf("listing networks: %w", err)
	}
	for _, n := range nets {
		if n.Name == network && len(n.Gateways) > 0 {
			return n.Gateways, nil
		}
	}
	return nil, fmt.Errorf("could not find the gateway of network %s", network)
}

// Bindings is the Docker port publication for a port list: loopback for local, every
// interface for public.
func Bindings(ports []appports.Port) []runtime.PortBinding {
	out := make([]runtime.PortBinding, 0, len(ports))
	for _, p := range ports {
		b := runtime.PortBinding{HostPort: p.HostPort, ContainerPort: p.HostPort, Protocol: p.Protocol}
		if p.Access == appports.AccessLocal {
			b.HostIP = loopback
		}
		out = append(out, b)
	}
	return out
}

// ConfigHash identifies everything that makes a running proxy stale: the rendered
// config, the bindings (a local-to-public change alters only those when the allowlist
// is the sole difference), and the image.
func ConfigHash(config []byte, bindings []runtime.PortBinding, imageID string) string {
	h := sha256.New()
	h.Write(config)
	for _, b := range bindings {
		_, _ = fmt.Fprintf(h, "|%s:%d/%s", b.HostIP, b.HostPort, b.Protocol)
	}
	h.Write([]byte("|" + imageID))
	return hex.EncodeToString(h.Sum(nil))
}

// ContainerConfig assembles the proxy container. ⛔ It carries LabelPortProxyFor and
// NOT LabelApplicationID: see runtime.LabelPortProxyFor.
func ContainerConfig(name, imageID, network, appID, appSlug string, gateways []string, ports []appports.Port) (runtime.ContainerConfig, string, error) {
	config, err := RenderConfig(appSlug, ports, gateways)
	if err != nil {
		return runtime.ContainerConfig{}, "", err
	}
	bindings := Bindings(ports)
	hash := ConfigHash(config, bindings, imageID)
	return runtime.ContainerConfig{
		Name:  name,
		Image: imageID,
		Env:   map[string]string{configEnv: string(config)},
		// Written then exec'd: the image's own entrypoint wants a Caddyfile.
		Entrypoint:   []string{"sh", "-c", `printf %s "$` + configEnv + `" > /tmp/l4.json && exec caddy run --config /tmp/l4.json`},
		Cmd:          []string{},
		Network:      network,
		PortBindings: bindings,
		Labels: map[string]string{
			runtime.LabelPortProxyFor:    appID,
			runtime.LabelPortProxyConfig: hash,
		},
		MemoryLimit: MemoryLimit,
		// ⚠️ NET_BIND_SERVICE comes back because the Caddy binary carries it as a FILE
		// capability (getcap: cap_net_bind_service=ep): with every capability dropped
		// from the bounding set the kernel refuses to exec it ("Operation not
		// permitted", exit 126) and the proxy never starts. It is the only one added.
		CapDrop:        []string{"ALL"},
		CapAdd:         []string{"NET_BIND_SERVICE"},
		SecurityOpt:    []string{"no-new-privileges"},
		ReadonlyRootfs: true,
		// Caddy autosaves its config to /config and keeps state in /data.
		Tmpfs: map[string]string{"/tmp": "", "/config": "", "/data": ""},
	}, hash, nil
}

// CaddyImageID is the content-addressed image the running Caddy container uses, so the
// proxy runs the same bytes with no pull. ok is false when no Caddy container is found.
func CaddyImageID(ctx context.Context, rt runtime.ContainerRuntime) (id string, ok bool, err error) {
	system, err := rt.ListSystemContainers(ctx)
	if err != nil {
		return "", false, fmt.Errorf("listing system containers: %w", err)
	}
	for _, c := range system {
		if c.Labels["belune-system"] != logcollector.SystemCaddy {
			continue
		}
		st, err := rt.ContainerStorage(ctx, c.ID)
		if err != nil {
			return "", false, fmt.Errorf("inspecting the Caddy container: %w", err)
		}
		if st.Image != "" {
			return st.Image, true, nil
		}
	}
	return "", false, nil
}

// State is the proxy's condition as the API reports it.
type State struct {
	State string `json:"state"`
	Error string `json:"error"`
}

// States the API reports. "none" means no proxy exists (and none is wanted or yet made).
const (
	StateNone       = "none"
	StateRunning    = "running"
	StateRestarting = "restarting"
	StateStarting   = "starting"
	StateFailed     = "failed"
)

// Describe maps an inspect onto a State. A container that is not running is "failed"
// whatever Docker's error says: an exited proxy serves nothing, and the error (address
// already in use, usually) is the thing the operator needs to see.
func Describe(st *runtime.ContainerState) State {
	if st == nil {
		return State{State: StateNone}
	}
	switch strings.ToLower(st.Status) {
	case "running":
		return State{State: StateRunning}
	case "restarting":
		return State{State: StateRestarting, Error: st.Error}
	case "created":
		if st.Error == "" {
			return State{State: StateStarting}
		}
	}
	msg := st.Error
	if msg == "" && st.ExitCode != 0 {
		msg = "exited with code " + strconv.Itoa(st.ExitCode)
	}
	return State{State: StateFailed, Error: msg}
}
