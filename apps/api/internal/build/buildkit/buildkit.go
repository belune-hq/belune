// Package buildkit locates the BuildKit daemon that app builds run on: the
// sidecar every install ships (infra/docker-compose.prod.yml), not the host
// Docker daemon's embedded builder.
package buildkit

import (
	"fmt"
	"net"
	"net/url"
	"os"
	"time"

	"github.com/belune-hq/belune/internal/netalias"
)

// Host returns the BuildKit daemon address, BUILDKIT_HOST or the dev default.
func Host() string {
	if h := os.Getenv("BUILDKIT_HOST"); h != "" {
		return netalias.NewQualifier(os.Getenv(netalias.DomainEnv)).Address(h)
	}
	return "tcp://localhost:1234"
}

// Check verifies that the BuildKit daemon is reachable via TCP.
func Check() error {
	host := Host()
	u, err := url.Parse(host)
	if err != nil {
		return fmt.Errorf("invalid BUILDKIT_HOST %q: %w", host, err)
	}

	addr := u.Host
	if addr == "" {
		addr = u.Path
	}

	conn, err := net.DialTimeout(u.Scheme, addr, 3*time.Second)
	if err != nil {
		return fmt.Errorf("BuildKit daemon is not reachable at %s — ensure BuildKit is running (see infra/docker-compose.yml): %w", host, err)
	}
	_ = conn.Close()
	return nil
}
