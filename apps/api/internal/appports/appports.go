// Package appports validates the TCP/UDP ports an application publishes through its
// layer-4 proxy container.
//
// Validation is shared by the API (which refuses a bad list) and the proxy config
// renderer (which trusts only what passed through here), so the rules live in one
// place. Nothing here touches Docker or the database.
package appports

import (
	"fmt"
	"net/netip"
	"sort"
	"strings"
)

const (
	ProtocolTCP = "tcp"
	ProtocolUDP = "udp"

	AccessLocal  = "local"
	AccessPublic = "public"

	// MaxPorts bounds one application's list: each port is a listener and a Docker
	// port binding, and the proxy is recreated as a whole on any change.
	MaxPorts = 20
	// MaxAllowEntries bounds one port's allowlist.
	MaxAllowEntries = 32
)

// reservedHostPorts are refused outright: SSH, and the main Caddy's HTTP and HTTPS.
// Any other port already held on the host is reported by Docker when the proxy
// starts, which is the only place that can know.
var reservedHostPorts = map[int]string{
	22:  "SSH",
	80:  "the proxy's HTTP port",
	443: "the proxy's HTTPS port",
}

// Port is one published port.
type Port struct {
	Protocol      string   `json:"protocol"`
	HostPort      int      `json:"host_port"`
	ContainerPort int      `json:"container_port"`
	Access        string   `json:"access"`
	AllowCIDRs    []string `json:"allow_cidrs"`
}

// Validate checks a full list and returns it canonicalised and in a stable order
// (protocol, then host port). The input is not modified.
func Validate(in []Port) ([]Port, error) {
	if len(in) > MaxPorts {
		return nil, fmt.Errorf("at most %d ports per application", MaxPorts)
	}
	out := make([]Port, 0, len(in))
	seen := map[string]bool{}
	for i, p := range in {
		n := i + 1
		switch p.Protocol {
		case ProtocolTCP, ProtocolUDP:
		default:
			return nil, fmt.Errorf("port %d: protocol must be tcp or udp", n)
		}
		if p.HostPort < 1 || p.HostPort > 65535 {
			return nil, fmt.Errorf("port %d: host port must be between 1 and 65535", n)
		}
		if p.ContainerPort < 1 || p.ContainerPort > 65535 {
			return nil, fmt.Errorf("port %d: container port must be between 1 and 65535", n)
		}
		if what, bad := reservedHostPorts[p.HostPort]; bad {
			return nil, fmt.Errorf("port %d: host port %d is reserved for %s", n, p.HostPort, what)
		}
		key := fmt.Sprintf("%s/%d", p.Protocol, p.HostPort)
		if seen[key] {
			return nil, fmt.Errorf("port %d: %s is listed more than once", n, key)
		}
		seen[key] = true

		cidrs, err := validateAccess(n, p)
		if err != nil {
			return nil, err
		}
		p.AllowCIDRs = cidrs
		out = append(out, p)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Protocol != out[j].Protocol {
			return out[i].Protocol < out[j].Protocol
		}
		return out[i].HostPort < out[j].HostPort
	})
	return out, nil
}

func validateAccess(n int, p Port) ([]string, error) {
	switch p.Access {
	case AccessLocal:
		// Loopback arrives at the proxy as the network gateway, so an allowlist could
		// never match what it appears to describe: binding 127.0.0.1 is the control.
		if len(p.AllowCIDRs) > 0 {
			return nil, fmt.Errorf("port %d: an allowlist only applies to public ports", n)
		}
		return []string{}, nil
	case AccessPublic:
		if len(p.AllowCIDRs) == 0 {
			return nil, fmt.Errorf("port %d: a public port needs an allowlist; to allow everyone, enter 0.0.0.0/0 (and ::/0) explicitly", n)
		}
		if len(p.AllowCIDRs) > MaxAllowEntries {
			return nil, fmt.Errorf("port %d: at most %d allowlist entries", n, MaxAllowEntries)
		}
		seen := map[string]bool{}
		out := make([]string, 0, len(p.AllowCIDRs))
		for _, raw := range p.AllowCIDRs {
			c, err := CanonicalCIDR(raw)
			if err != nil {
				return nil, fmt.Errorf("port %d: %w", n, err)
			}
			if !seen[c] {
				seen[c] = true
				out = append(out, c)
			}
		}
		return out, nil
	default:
		return nil, fmt.Errorf("port %d: access must be local or public", n)
	}
}

// CanonicalCIDR accepts an address or a CIDR and returns the masked prefix form
// (a bare address becomes /32 or /128; host bits are cleared; an IPv4-mapped IPv6
// address becomes IPv4), so two spellings of one range compare equal.
func CanonicalCIDR(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", fmt.Errorf("an allowlist entry is empty")
	}
	if strings.Contains(s, "/") {
		pfx, err := netip.ParsePrefix(s)
		if err != nil {
			return "", fmt.Errorf("%q is not a valid address or CIDR", raw)
		}
		return unmapPrefix(pfx).Masked().String(), nil
	}
	addr, err := netip.ParseAddr(s)
	if err != nil || addr.Zone() != "" {
		return "", fmt.Errorf("%q is not a valid address or CIDR", raw)
	}
	addr = addr.Unmap()
	return netip.PrefixFrom(addr, addr.BitLen()).String(), nil
}

// unmapPrefix rewrites ::ffff:a.b.c.d/N (N >= 96) as the IPv4 prefix a.b.c.d/(N-96).
func unmapPrefix(p netip.Prefix) netip.Prefix {
	if p.Addr().Is4In6() && p.Bits() >= 96 {
		return netip.PrefixFrom(p.Addr().Unmap(), p.Bits()-96)
	}
	return p
}
