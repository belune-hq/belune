package handler

import (
	"encoding/json"
	"log/slog"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/belune-hq/belune/internal/appports"
	"github.com/belune-hq/belune/internal/portproxy"
	"github.com/belune-hq/belune/internal/proxy/capability"
	"github.com/belune-hq/belune/internal/server/middleware"
	"github.com/belune-hq/belune/internal/service"
	"github.com/belune-hq/belune/internal/store"
	"github.com/belune-hq/belune/internal/store/generated"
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
	ctx := r.Context()
	if _, err := h.appService.TargetApplication(ctx, h.queries, applicationUUID, service.ChangePorts); err != nil {
		writeChangeError(w, r, err, "failed to save ports")
		return
	}
	app, err := h.queries.GetApplicationWithProjectSlug(ctx, applicationUUID)
	if err != nil {
		writeError(w, http.StatusNotFound, "application not found")
		return
	}

	var req updateApplicationPortsRequest
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil || req.Ports == nil {
		writeError(w, http.StatusBadRequest, "invalid request body: expected {\"ports\": [...]}")
		return
	}
	var createdBy pgtype.UUID
	_ = createdBy.Scan(middleware.UserIDFromContext(ctx))

	var (
		ports []appports.Port
		rows  []generated.ApplicationPort
	)
	err = store.WithTx(ctx, h.db, func(q *generated.Queries) error {
		var err error
		ports, rows, err = h.appService.SetPorts(ctx, q, applicationUUID, req.Ports, service.PortsOptions{
			Capabilities: h.capabilitySet(r),
			CreatedBy:    createdBy,
		})
		return err
	})
	if err != nil {
		writeChangeError(w, r, err, "failed to save ports")
		return
	}

	h.audit(r, "application.ports.update", "application", applicationID, map[string]any{"ports": ports})

	// Only after the commit: the rows are the truth, the proxy follows.
	h.appService.SyncPortProxy(applicationUUID)

	writeJSON(w, http.StatusOK, h.portsView(r, app, rows))
}
