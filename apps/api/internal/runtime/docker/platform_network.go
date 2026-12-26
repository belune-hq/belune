package docker

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	cerrdefs "github.com/containerd/errdefs"
	networktypes "github.com/docker/docker/api/types/network"

	"github.com/belune-hq/belune/internal/netalias"
	"github.com/belune-hq/belune/internal/pkg/metrics"
	"github.com/belune-hq/belune/internal/runtime"
)

// platformGwPriority puts Belune's own containers' project networks below their
// compose network, so a platform name such as `postgres` always resolves there.
// Without it the network whose name sorts first wins, and `belune-<slug>` sorts
// before `belune_default`.
const platformGwPriority = -1000

// Two passes attaching one container at once would undo each other's work.
var platformAttach sync.Mutex

// ConnectContainerToNetwork attaches a PLATFORM container (the API, Caddy) to a
// project network at platformGwPriority. It is idempotent, and re-attaches an
// endpoint made at a higher priority, since Docker cannot change one in place.
//
// Below Docker 28 there is no priority to set, and no alias is ever applied.
func (c *Client) ConnectContainerToNetwork(ctx context.Context, containerID, networkName string) (err error) {
	defer func() { metrics.RecordDockerOp("connect_network", err) }()
	platformAttach.Lock()
	defer platformAttach.Unlock()

	version, err := c.DaemonAPIVersion(ctx)
	if err != nil {
		return err
	}
	inspect, err := c.cli.ContainerInspect(ctx, containerID)
	if cerrdefs.IsNotFound(err) {
		return fmt.Errorf("connect %s to network %s: %w", containerID, networkName, runtime.ErrContainerNotFound)
	}
	if err != nil {
		return fmt.Errorf("inspect container %s: %w", containerID, err)
	}
	if inspect.NetworkSettings != nil {
		if endpoint, ok := inspect.NetworkSettings.Networks[networkName]; ok {
			if !netalias.Supported(version) || endpoint.GwPriority <= platformGwPriority {
				return nil
			}
			if err := c.cli.NetworkDisconnect(ctx, networkName, containerID, true); err != nil {
				return fmt.Errorf("re-attach %s to network %s: %w", containerID, networkName, err)
			}
			// Reconnect even if the caller has given up: it is off the network now.
			var cancel context.CancelFunc
			ctx, cancel = context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
			defer cancel()
		}
	}
	err = c.cli.NetworkConnect(ctx, networkName, containerID, &networktypes.EndpointSettings{GwPriority: platformGwPriority})
	if err != nil && !strings.Contains(err.Error(), "already exists") {
		return fmt.Errorf("connect container %s to network %s: %w", containerID, networkName, err)
	}
	return nil
}

// SetNetworkAliases replaces a container's extra names on a network by
// re-attaching it, which drops its open connections there. A container that does
// not exist is left alone: it gets the names when it is created.
func (c *Client) SetNetworkAliases(ctx context.Context, containerID, networkName string, aliases []string) (err error) {
	defer func() { metrics.RecordDockerOp("set_network_aliases", err) }()

	inspect, err := c.cli.ContainerInspect(ctx, containerID)
	if cerrdefs.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("inspect container %s: %w", containerID, err)
	}
	if inspect.NetworkSettings == nil {
		return nil
	}
	endpoint, attached := inspect.NetworkSettings.Networks[networkName]
	if !attached {
		return nil
	}
	current := endpoint.Aliases
	if err := c.cli.NetworkDisconnect(ctx, networkName, containerID, true); err != nil {
		return fmt.Errorf("disconnect %s from %s: %w", containerID, networkName, err)
	}
	if err = c.cli.NetworkConnect(ctx, networkName, containerID, &networktypes.EndpointSettings{Aliases: aliases}); err != nil {
		// Off the network is worse than the old names.
		if back := c.cli.NetworkConnect(ctx, networkName, containerID, &networktypes.EndpointSettings{Aliases: current}); back != nil {
			return fmt.Errorf("set aliases on %s: %w; reconnecting also failed: %v", containerID, err, back)
		}
		return fmt.Errorf("set aliases on %s: %w", containerID, err)
	}
	return nil
}

// NetworkPeerNames lists every name that resolves on the networks containerID is
// on, leaving out those skip selects: the containers there and their aliases.
func (c *Client) NetworkPeerNames(ctx context.Context, containerID string, skip func(network string) bool) (names []string, err error) {
	defer func() { metrics.RecordDockerOp("network_peer_names", err) }()

	self, err := c.cli.ContainerInspect(ctx, containerID)
	if cerrdefs.IsNotFound(err) {
		return nil, nil // not running in Docker: nothing has a network of its own
	}
	if err != nil {
		return nil, fmt.Errorf("inspect container %s: %w", containerID, err)
	}
	if self.NetworkSettings == nil {
		return nil, nil
	}
	for network := range self.NetworkSettings.Networks {
		if skip(network) {
			continue
		}
		info, err := c.cli.NetworkInspect(ctx, network, networktypes.InspectOptions{})
		if err != nil {
			return nil, fmt.Errorf("inspect network %s: %w", network, err)
		}
		for id := range info.Containers {
			peer, err := c.cli.ContainerInspect(ctx, id)
			if err != nil {
				return nil, fmt.Errorf("inspect container %s: %w", id, err)
			}
			names = append(names, strings.TrimPrefix(peer.Name, "/"))
			if peer.NetworkSettings != nil {
				if endpoint, ok := peer.NetworkSettings.Networks[network]; ok {
					names = append(names, endpoint.Aliases...)
					names = append(names, endpoint.DNSNames...)
				}
			}
		}
	}
	slices.Sort(names)
	return slices.Compact(names), nil
}
