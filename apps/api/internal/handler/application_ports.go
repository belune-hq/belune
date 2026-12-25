package handler

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"

	"github.com/go-chi/chi/v5"
	"github.com/hibiken/asynq"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/belune-hq/belune/internal/appports"
	"github.com/belune-hq/belune/internal/depwait"
	"github.com/belune-hq/belune/internal/portproxy"
	"github.com/belune-hq/belune/internal/proxy/capability"
	"github.com/belune-hq/belune/internal/server/middleware"
	"github.com/belune-hq/belune/internal/store"
	"github.com/belune-hq/belune/internal/store/generated"
	"github.com/belune-hq/belune/internal/worker"
)

// TCP/UDP ports an application accepts from outside, through a per-application
// layer-4 proxy container (internal/portproxy). Changes are admin + session only (see
// routes.go): publishing a host port is exposure to the network, so a leaked admin
// token must not be able to do it. No MCP tool, on purpose.
//
// The request only stores rows and enqueues worker.TypeReconcileAppPorts; Docker is
// never touched on this path.

type appPortResponse struct {
	ID            string   `json:"id"`
	Protocol      string   `json:"protocol"`
	HostPort      int      `json:"host_port"`
	ContainerPort int      `json:"container_port"`
	Access        string   `json:"access"`
	AllowCIDRs    []string `json:"allow_cidrs"`
	CreatedAt     string   `json:"created_at"`
}

type appPortsResponse struct {
	// Available is false only when Caddy is KNOWN to lack the layer4 module; Capability
	// carries the three-way answer, because "unknown" (the probe could not ask) must not
	// be reported as a missing module.
	Available  bool              `json:"available"`
	Capability string            `json:"capability"`
	Ports      []appPortResponse `json:"ports"`
	Proxy      portproxy.State   `json:"proxy"`
}

func toAppPortResponse(p generated.ApplicationPort) appPortResponse {
	cidrs := p.AllowCidrs
	if cidrs == nil {
		cidrs = []string{}
	}
	return appPortResponse{
		ID:            uuidToString(p.ID),
		Protocol:      p.Protocol,
		HostPort:      int(p.HostPort),
		ContainerPort: int(p.ContainerPort),
		Access:        p.Access,
		AllowCIDRs:    cidrs,
		CreatedAt:     p.CreatedAt.Time.Format("2006-01-02T15:04:05Z07:00"),
	}
}

// portsView builds the response for one application: rows, capability, and the proxy's
// state read from Docker (no column stores it).
func (h *Handler) portsView(r *http.Request, app generated.GetApplicationWithProjectSlugRow, rows []generated.ApplicationPort) appPortsResponse {
	capState := featureState(h.capabilitySet(r), capability.ModuleLayer4)
	out := appPortsResponse{
		Available:  capState != featureUnavailable,
		Capability: capState,
		Ports:      make([]appPortResponse, 0, len(rows)),
		Proxy:      h.portProxyState(r, app),
	}
	for _, p := range rows {
		out.Ports = append(out.Ports, toAppPortResponse(p))
	}
	return out
}

func (h *Handler) portProxyState(r *http.Request, app generated.GetApplicationWithProjectSlugRow) portproxy.State {
	name, err := portproxy.ContainerName(app.Slug)
	if err != nil {
		return portproxy.State{State: portproxy.StateNone}
	}
	rt, err := h.runtimes.For(r.Context(), app.ServerID)
	if err != nil {
		return portproxy.State{State: "unknown", Error: "could not reach the application's server"}
	}
	st, err := rt.InspectContainerState(r.Context(), name)
	if err != nil {
		slog.Warn("could not inspect the port proxy", "container", name, "error", err)
		return portproxy.State{State: "unknown", Error: "could not read the proxy's state from Docker"}
	}
	return portproxy.Describe(st)
}

//apidoc:tag applications/domains
//apidoc:title Get Application Ports
//apidoc:order 21
func (h *Handler) GetApplicationPorts(w http.ResponseWriter, r *http.Request) {
	var applicationUUID pgtype.UUID
	if err := applicationUUID.Scan(chi.URLParam(r, "applicationId")); err != nil {
		writeError(w, http.StatusBadRequest, "invalid application id")
		return
	}
	if !h.canAccessApplication(r, applicationUUID) {
		writeError(w, http.StatusForbidden, "access denied")
		return
	}
	app, err := h.queries.GetApplicationWithProjectSlug(r.Context(), applicationUUID)
	if err != nil {
		writeError(w, http.StatusNotFound, "application not found")
		return
	}
	rows, err := h.queries.ListApplicationPorts(r.Context(), applicationUUID)
	if err != nil {
		writeServerError(w, r, "failed to list ports", err)
		return
	}
	writeJSON(w, http.StatusOK, h.portsView(r, app, rows))
}

type updateApplicationPortsRequest struct {
	Ports []appports.Port `json:"ports"`
}

// hostPortKey pulls "(tcp, 25565)" out of the unique violation's detail, so the 409
// can name the port without naming the other application.
var hostPortKey = regexp.MustCompile(`\(protocol, host_port\)=\((\w+), (\d+)\)`)

//apidoc:tag applications/domains
//apidoc:title Update Application Ports
//apidoc:order 22
func (h *Handler) UpdateApplicationPorts(w http.ResponseWriter, r *http.Request) {
	applicationID := chi.URLParam(r, "applicationId")
	var applicationUUID pgtype.UUID
	if err := applicationUUID.Scan(applicationID); err != nil {
		writeError(w, http.StatusBadRequest, "invalid application id")
		return
	}
	if !h.canAccessApplication(r, applicationUUID) {
		writeError(w, http.StatusForbidden, "access denied")
		return
	}
	app, err := h.queries.GetApplicationWithProjectSlug(r.Context(), applicationUUID)
	if err != nil {
		writeError(w, http.StatusNotFound, "application not found")
		return
	}
	// A preview runs untrusted PR code and is redeployed on every push; it must never
	// open a host port. Previews don't inherit the parent's ports, but this route takes
	// any application id.
	if app.ParentApplicationID.Valid {
		writeError(w, http.StatusBadRequest, "preview deployments cannot publish ports; add the port to the parent application")
		return
	}

	var req updateApplicationPortsRequest
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil || req.Ports == nil {
		writeError(w, http.StatusBadRequest, "invalid request body: expected {\"ports\": [...]}")
		return
	}
	ports, err := appports.Validate(req.Ports)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	// Clearing is always allowed (a service switched to a job has none to clear, but an
	// old row must stay removable); adding is not.
	if len(ports) > 0 {
		if cur, err := h.queries.GetApplication(r.Context(), applicationUUID); err == nil && cur.RunMode == depwait.RunModeJob {
			writeError(w, http.StatusBadRequest, depwait.JobRefusal("TCP/UDP ports"))
			return
		}
	}

	// A child has no address to publish on: the parent's port reaches its listener.
	if len(ports) > 0 {
		cur, err := h.queries.GetApplication(r.Context(), applicationUUID)
		if err != nil {
			writeServerError(w, r, "failed to read application", err)
			return
		}
		if h.refuseChild(w, r, cur, "TCP/UDP ports", "add the port on %s instead") {
			return
		}
	}

	// Only a Caddy known to lack layer4 refuses, and only for a non-empty list: clearing
	// ports must always work, or an install that swapped its Caddy image could never
	// remove them. "Unknown" stores the list and lets the worker decide.
	if len(ports) > 0 && featureState(h.capabilitySet(r), capability.ModuleLayer4) == featureUnavailable {
		writeError(w, http.StatusConflict,
			"this Caddy does not include the layer4 module ("+capability.ModuleLayer4+"); use the Belune Caddy image")
		return
	}

	ctx := r.Context()
	var createdBy pgtype.UUID
	_ = createdBy.Scan(middleware.UserIDFromContext(ctx))

	var rows []generated.ApplicationPort
	err = store.WithTx(ctx, h.db, func(q *generated.Queries) error {
		if err := q.DeleteApplicationPorts(ctx, applicationUUID); err != nil {
			return fmt.Errorf("clearing ports: %w", err)
		}
		rows = rows[:0]
		for _, p := range ports {
			row, err := q.InsertApplicationPort(ctx, generated.InsertApplicationPortParams{
				ApplicationID: applicationUUID,
				Protocol:      p.Protocol,
				HostPort:      int32(p.HostPort),
				ContainerPort: int32(p.ContainerPort),
				Access:        p.Access,
				AllowCidrs:    p.AllowCIDRs,
				CreatedBy:     createdBy,
			})
			if err != nil {
				return err
			}
			rows = append(rows, row)
		}
		return nil
	})
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			msg := "a port in this list is already used by another application"
			if m := hostPortKey.FindStringSubmatch(pgErr.Detail); m != nil {
				msg = m[1] + "/" + m[2] + " is already used by another application"
			}
			writeError(w, http.StatusConflict, msg)
			return
		}
		writeServerError(w, r, "failed to save ports", err)
		return
	}

	h.audit(r, "application.ports.update", "application", applicationID, map[string]any{"ports": ports})

	// The rows are the truth; the proxy follows. A failed enqueue is not a failed
	// request: the periodic sweep converges it, and saying so beats a 500 for a change
	// that did save.
	if task, opts, err := worker.NewReconcileAppPortsTask(applicationUUID); err != nil {
		slog.Error("could not build the ports reconcile task", "error", err)
	} else if _, err := h.asynq.Enqueue(task, append(opts, asynq.Queue("default"))...); err != nil {
		slog.Warn("could not enqueue the ports reconcile; the periodic sweep will apply it",
			"application_id", applicationID, "error", err)
	}

	writeJSON(w, http.StatusOK, h.portsView(r, app, rows))
}
