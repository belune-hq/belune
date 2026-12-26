package netalias

import (
	"net"
	"net/url"
	"strconv"
	"strings"

	"github.com/docker/docker/api/types/versions"
)

// Supported reports whether a daemon speaking apiVersion can set the gateway
// priority that keeps an alias from taking over a platform name.
func Supported(apiVersion string) bool {
	return !versions.LessThan(apiVersion, MinDockerAPI)
}

// BareHost is the dotless hostname an address is dialled by, or "" when it has
// none: only such a name can be answered by an alias. Accepts a URL, host:port,
// a bare host, or git's scp form.
func BareHost(address string) string {
	address = strings.TrimSpace(address)
	if address == "" {
		return ""
	}
	var host string
	if strings.Contains(address, "://") {
		u, err := url.Parse(address)
		if err != nil || u.Scheme == "unix" {
			return ""
		}
		host = u.Hostname()
	} else {
		if i := strings.LastIndex(address, "@"); i >= 0 {
			address = address[i+1:]
		}
		address, _, _ = strings.Cut(address, "/")
		if h, rest, ok := strings.Cut(address, ":"); ok {
			// host:port, or scp's host:path. An IPv6 literal is not a name.
			if strings.Contains(rest, ":") {
				return ""
			}
			address = h
		}
		host = address
	}
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	if _, err := strconv.Atoi(host); err == nil || strings.Contains(host, ".") || net.ParseIP(host) != nil {
		return ""
	}
	return host
}
