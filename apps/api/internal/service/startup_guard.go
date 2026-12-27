package service

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/belune-hq/belune/internal/config"
	"github.com/belune-hq/belune/internal/netalias"
	"github.com/belune-hq/belune/internal/runtime"
)

const startupGuardTimeout = 15 * time.Second

// Networks Belune creates for projects carry this label. The compose network of
// a dev stack is also named belune-*, and its postgres answers to `postgres`.
const (
	managedByLabel = "managed-by"
	managedByValue = "belune"
)

// CheckPlatformNames refuses to start when a container on a project network
// answers to a bare name Belune is about to dial. An address edited into .env
// never passed CheckAddress, so this runs before the first connection is made.
//
// Docker being unreachable is logged and let through: it was not a startup
// dependency before this check.
func CheckPlatformNames(ctx context.Context, cfg *config.Config, rt runtime.ContainerRuntime) error {
	var hosts []string
	for _, address := range configuredAddresses(cfg) {
		// No alias can be localhost, or carry the ID Belune's own names do.
		if host := netalias.BareHost(address); host != "" && host != "localhost" && !netalias.Minted(host) {
			hosts = append(hosts, host)
		}
	}
	slices.Sort(hosts)
	hosts = slices.Compact(hosts)
	if len(hosts) == 0 {
		return nil
	}

	ctx, cancel := context.WithTimeout(ctx, startupGuardTimeout)
	defer cancel()
	unchecked := func(err error) error {
		slog.Warn("could not check the project networks for names Belune connects to", "error", err)
		return nil
	}
	networks, err := rt.ListNetworks(ctx)
	if err != nil {
		return unchecked(err)
	}
	for _, network := range networks {
		if !strings.HasPrefix(network.Name, "belune-") || network.Labels[managedByLabel] != managedByValue {
			continue
		}
		for _, host := range hosts {
			holders, err := rt.NetworkAliasHolders(ctx, network.Name, host)
			if err != nil {
				return unchecked(err)
			}
			if len(holders) > 0 {
				return fmt.Errorf("refusing to start: Belune is configured to connect to %q, but the container %s on the project network %s answers to that name. "+
					"Change the address in .env to a dotted name or an IP, or take the name away with: docker network disconnect %s %s (then redeploy that app, which is off the network until you do)",
					host, holders[0], network.Name, network.Name, holders[0])
			}
		}
	}
	return nil
}
