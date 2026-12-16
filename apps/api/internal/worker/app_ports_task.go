package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/hibiken/asynq"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/belune-hq/belune/internal/appports"
	"github.com/belune-hq/belune/internal/naming"
	"github.com/belune-hq/belune/internal/portproxy"
	"github.com/belune-hq/belune/internal/proxy/capability"
	"github.com/belune-hq/belune/internal/runtime"
	"github.com/belune-hq/belune/internal/store/generated"
)

const (
	// TypeReconcileAppPorts makes one application's port-proxy container match its
	// application_ports rows.
	TypeReconcileAppPorts = "app_ports:reconcile"
	// TypeAppPortsSweep reconciles every application that has ports, so a proxy removed
	// by hand, or one left on an old Caddy image, converges without anyone touching the
	// application.
	TypeAppPortsSweep = "app_ports:sweep"

	portProxyCreateTimeout = 30 * time.Second
	portProxyRemoveTimeout = 15 * time.Second
)

// ReconcileAppPortsPayload is the task's JSON.
type ReconcileAppPortsPayload struct {
	ApplicationID string `json:"application_id"`
}

// NewReconcileAppPortsTask builds the per-application task. Retried a few times: a
// Docker hiccup or a Caddy container that is mid-restart should not leave a port down
// until the next sweep.
func NewReconcileAppPortsTask(appID pgtype.UUID) (*asynq.Task, []asynq.Option, error) {
	body, err := json.Marshal(ReconcileAppPortsPayload{ApplicationID: appID.String()})
	if err != nil {
		return nil, nil, fmt.Errorf("marshal reconcile payload: %w", err)
	}
	return asynq.NewTask(TypeReconcileAppPorts, body), []asynq.Option{asynq.MaxRetry(3)}, nil
}

// appPortsLocks serialises reconciles of one application: a PUT and a sweep running
// together would each see "no proxy" and race to create the same container name.
var appPortsLocks sync.Map // application id -> *sync.Mutex

func lockAppPorts(appID string) func() {
	m, _ := appPortsLocks.LoadOrStore(appID, &sync.Mutex{})
	mu := m.(*sync.Mutex)
	mu.Lock()
	return mu.Unlock
}

// HandleReconcileAppPortsTask is the asynq entry point.
func (h *TaskHandler) HandleReconcileAppPortsTask(ctx context.Context, t *asynq.Task) error {
	var p ReconcileAppPortsPayload
	if err := json.Unmarshal(t.Payload(), &p); err != nil {
		return errors.Join(fmt.Errorf("unmarshal reconcile payload: %w", err), asynq.SkipRetry)
	}
	appID, err := parseUUID(p.ApplicationID)
	if err != nil {
		return errors.Join(fmt.Errorf("invalid application_id: %w", err), asynq.SkipRetry)
	}
	return h.ReconcileAppPorts(ctx, appID)
}

// HandleAppPortsSweep reconciles every application that has ports. One failure never
// stops the rest.
func (h *TaskHandler) HandleAppPortsSweep(ctx context.Context) {
	ids, err := h.Queries.ListApplicationIDsWithPorts(ctx)
	if err != nil {
		slog.Warn("app ports sweep: could not list applications", "error", err)
		return
	}
	for _, id := range ids {
		if err := h.ReconcileAppPorts(ctx, id); err != nil {
			slog.Warn("app ports sweep: reconcile failed", "application_id", id.String(), "error", err)
		}
	}
}

// ReconcileAppPorts makes reality match the rows:
//   - no rows: remove the proxy if there is one;
//   - rows: create the proxy when it is missing, or when its config hash (rendered
//     config + bindings + image) differs from what the rows and the current Caddy image
//     say; start one that exists but is not running;
//   - Caddy lacks layer4: create nothing and leave any existing proxy alone. Two gates:
//     the PUT refuses new config, and stored rows must not break anything when an
//     operator later swaps Caddy for a stock image.
//
// A recreate drops that application's ports for a few seconds. Application deploys,
// stops and restarts never come through here: the proxy forwards to a stable alias.
func (h *TaskHandler) ReconcileAppPorts(ctx context.Context, appID pgtype.UUID) error {
	defer lockAppPorts(appID.String())()

	row, err := h.Queries.GetApplicationWithProjectSlug(ctx, appID)
	if err != nil {
		// A deleted application: its proxy is removed by the delete path, and by the
		// orphan sweep if that was missed. Nothing to converge.
		return nil
	}
	rt, err := h.Runtimes.For(ctx, row.ServerID)
	if err != nil {
		return fmt.Errorf("reaching the application's server: %w", err)
	}
	name, err := portproxy.ContainerName(row.Slug)
	if err != nil {
		return errors.Join(err, asynq.SkipRetry)
	}
	rows, err := h.Queries.ListApplicationPorts(ctx, appID)
	if err != nil {
		return fmt.Errorf("listing ports: %w", err)
	}

	existing, err := rt.InspectContainerState(ctx, name)
	if err != nil {
		return fmt.Errorf("inspecting the port proxy: %w", err)
	}

	if len(rows) == 0 {
		if existing != nil {
			removePortProxy(ctx, rt, name)
		}
		return nil
	}

	if h.Capabilities != nil {
		if set := h.Capabilities.Capabilities(ctx); set.Known() && !set.Has(capability.ModuleLayer4) {
			slog.Warn("app ports: Caddy has no layer4 module, so the port proxy was not changed",
				"application_id", appID.String())
			return nil
		}
	}

	ports, err := portsFromRows(rows)
	if err != nil {
		return errors.Join(fmt.Errorf("stored ports are invalid: %w", err), asynq.SkipRetry)
	}
	imageID, ok, err := portproxy.CaddyImageID(ctx, rt)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("no Caddy container found to take the port proxy's image from")
	}

	network := naming.ProjectNetworkName(row.ProjectSlug)
	// The network must exist to have a gateway to guard against (see RenderConfig).
	if err := rt.CreateNetwork(context.WithoutCancel(ctx), network); err != nil {
		return fmt.Errorf("ensuring the project network: %w", err)
	}
	gateways, err := portproxy.Gateways(ctx, rt, network)
	if err != nil {
		return err
	}
	cfg, hash, err := portproxy.ContainerConfig(name, imageID, network, appID.String(), row.Slug, gateways, ports)
	if err != nil {
		return errors.Join(err, asynq.SkipRetry)
	}

	if existing != nil && existing.Labels[runtime.LabelPortProxyConfig] == hash {
		if st := portproxy.Describe(existing).State; st == portproxy.StateRunning || st == portproxy.StateRestarting {
			return nil
		}
		// Present and current but stopped: a failed first start (a host port that was
		// taken), a Docker restart, a manual stop. Try again; Docker reports why if it
		// still cannot.
		startCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), portProxyCreateTimeout)
		defer cancel()
		if err := rt.StartContainer(startCtx, name); err != nil {
			slog.Warn("app ports: the port proxy could not start", "application_id", appID.String(), "error", err)
		}
		return nil
	}

	// Detached: a cancelled task context must not turn the removal into a silent no-op
	// and leave the old proxy holding the ports the new one is about to bind.
	bg := context.WithoutCancel(ctx)
	if existing != nil {
		removePortProxy(bg, rt, name)
	}
	createCtx, cancel := context.WithTimeout(bg, portProxyCreateTimeout)
	defer cancel()
	if _, err := rt.CreateContainer(createCtx, cfg); err != nil {
		return fmt.Errorf("creating the port proxy: %w", err)
	}
	// A failed start is not a failed task: the container is kept, so its State.Error
	// (address already in use, usually) is what the API reports, and the sweep retries.
	if err := rt.StartContainer(createCtx, name); err != nil {
		slog.Warn("app ports: the port proxy could not start", "application_id", appID.String(), "error", err)
	}
	return nil
}

func removePortProxy(ctx context.Context, rt runtime.ContainerRuntime, name string) {
	rmCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), portProxyRemoveTimeout)
	defer cancel()
	// RemoveContainer forces, so there is no grace to wait out: the proxy holds no state.
	if err := rt.RemoveContainer(rmCtx, name); err != nil {
		slog.Warn("app ports: could not remove the port proxy", "container", name, "error", err)
	}
}

func portsFromRows(rows []generated.ApplicationPort) ([]appports.Port, error) {
	in := make([]appports.Port, 0, len(rows))
	for _, r := range rows {
		in = append(in, appports.Port{
			Protocol:      r.Protocol,
			HostPort:      int(r.HostPort),
			ContainerPort: int(r.ContainerPort),
			Access:        r.Access,
			AllowCIDRs:    r.AllowCidrs,
		})
	}
	return appports.Validate(in)
}
