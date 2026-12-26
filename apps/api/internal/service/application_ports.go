package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"regexp"

	"github.com/hibiken/asynq"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/belune-hq/belune/internal/appports"
	"github.com/belune-hq/belune/internal/depwait"
	"github.com/belune-hq/belune/internal/portproxy"
	"github.com/belune-hq/belune/internal/proxy/capability"
	"github.com/belune-hq/belune/internal/store/generated"
)

// hostPortKey pulls "(tcp, 25565)" out of the unique violation's detail, so the 409
// can name the port without naming the other application.
var hostPortKey = regexp.MustCompile(`\(protocol, host_port\)=\((\w+), (\d+)\)`)

// PortsOptions is what SetPorts needs beyond the list itself.
type PortsOptions struct {
	// Capabilities is what the running Caddy can do; the zero Set means unknown.
	Capabilities capability.Set
	CreatedBy    pgtype.UUID
}

// SetPorts REPLACES the application's published ports and returns the normalised list
// and the stored rows. Admin + session at the route; see change_errors.go.
//
// ⚠️ It deletes before it inserts, so q must be a transaction. It only writes: call
// SyncPortProxy AFTER that transaction commits, never inside it, or a rollback leaves
// a queued job for ports that were never saved.
func (s *ApplicationService) SetPorts(ctx context.Context, q *generated.Queries, appID pgtype.UUID, in []appports.Port, opts PortsOptions) ([]appports.Port, []generated.ApplicationPort, error) {
	app, err := s.TargetApplication(ctx, q, appID, ChangePorts)
	if err != nil {
		return nil, nil, err
	}
	ports, err := appports.Validate(in)
	if err != nil {
		return nil, nil, badRequest(err.Error())
	}

	// Clearing is always allowed (a service switched to a job has none to clear, but an
	// old row must stay removable); adding is not.
	if len(ports) > 0 {
		if app.RunMode == depwait.RunModeJob {
			return nil, nil, badRequest(depwait.JobRefusal("TCP/UDP ports"))
		}
		// A child has no address to publish on: the parent's port reaches its listener.
		if err := s.childRefusal(ctx, q, app, "TCP/UDP ports", "add the port on %s instead"); err != nil {
			return nil, nil, err
		}
		// Only a Caddy known to lack layer4 refuses, and only for a non-empty list:
		// clearing ports must always work, or an install that swapped its Caddy image
		// could never remove them. "Unknown" stores the list and lets the worker decide.
		if opts.Capabilities.Known() && !opts.Capabilities.Has(capability.ModuleLayer4) {
			return nil, nil, conflict("this Caddy does not include the layer4 module (" + capability.ModuleLayer4 + "); use the Belune Caddy image")
		}
	}

	if err := q.DeleteApplicationPorts(ctx, appID); err != nil {
		return nil, nil, failed("failed to save ports", fmt.Errorf("clearing ports: %w", err))
	}
	var rows []generated.ApplicationPort
	for _, p := range ports {
		row, err := q.InsertApplicationPort(ctx, generated.InsertApplicationPortParams{
			ApplicationID: appID,
			Protocol:      p.Protocol,
			HostPort:      int32(p.HostPort),
			ContainerPort: int32(p.ContainerPort),
			Access:        p.Access,
			AllowCidrs:    p.AllowCIDRs,
			CreatedBy:     opts.CreatedBy,
		})
		if err != nil {
			var pgErr *pgconn.PgError
			if errors.As(err, &pgErr) && pgErr.Code == "23505" {
				msg := "a port in this list is already used by another application"
				if m := hostPortKey.FindStringSubmatch(pgErr.Detail); m != nil {
					msg = m[1] + "/" + m[2] + " is already used by another application"
				}
				return nil, nil, conflict(msg)
			}
			return nil, nil, failed("failed to save ports", err)
		}
		rows = append(rows, row)
	}
	return ports, rows, nil
}

// SyncPortProxy queues the job that makes the application's port proxy match its
// stored ports. It reports nothing: a failed enqueue is not a failed change, because
// the periodic sweep converges it.
func (s *ApplicationService) SyncPortProxy(appID pgtype.UUID) {
	if s.tasks == nil {
		slog.Warn("no task queue; the periodic sweep will apply the ports", "application_id", uuidToString(appID))
		return
	}
	if task, opts, err := portproxy.NewReconcileTask(appID); err != nil {
		slog.Error("could not build the ports reconcile task", "error", err)
	} else if _, err := s.tasks.Enqueue(task, append(opts, asynq.Queue("default"))...); err != nil {
		slog.Warn("could not enqueue the ports reconcile; the periodic sweep will apply it",
			"application_id", uuidToString(appID), "error", err)
	}
}
