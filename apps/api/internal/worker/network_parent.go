package worker

import (
	"context"
	"fmt"

	"github.com/belune-hq/belune/internal/instances"
	"github.com/belune-hq/belune/internal/runtime"
)

// runningNetworkParent returns the container name of dc's network parent, read from
// the parent's instance row (never minted), and refuses unless it is running.
func (h *TaskHandler) runningNetworkParent(ctx context.Context, dc *deployContext) (string, error) {
	parent, err := h.Queries.GetApplication(ctx, dc.app.NetworkParentID)
	if err != nil {
		return "", fmt.Errorf("reading the network parent: %w", err)
	}
	names, err := instances.OwnRoutableContainerNames(ctx, h.Queries, parent.ID)
	if err != nil {
		return "", fmt.Errorf("network parent %s is not running: %w", parent.Name, err)
	}
	st, err := dc.runtime.InspectContainerState(ctx, names[0])
	if err != nil {
		return "", fmt.Errorf("checking network parent %s: %w", parent.Name, err)
	}
	if st == nil || st.Status != "running" {
		return "", fmt.Errorf("network parent %s is not running", parent.Name)
	}
	return names[0], nil
}

// joinNetworkParent turns cfg into a container inside the parent's network.
func (h *TaskHandler) joinNetworkParent(ctx context.Context, dc *deployContext, cfg *runtime.ContainerConfig) error {
	name, err := h.runningNetworkParent(ctx, dc)
	if err != nil {
		return err
	}
	cfg.JoinNetworkOf = name
	cfg.Network, cfg.NetworkAliases, cfg.Ports = "", nil, nil
	dc.networkParent = name
	return nil
}
