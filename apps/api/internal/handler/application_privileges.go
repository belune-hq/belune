package handler

import (
	"encoding/json"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/belune-hq/belune/internal/service"
)

// Extra Linux capabilities and host devices widen what a container can do to the
// host, so changing them is admin + session only (see routes.go), with no MCP tool.
// The profile (PUT …/runtime) stays member-level and never touches these.

type applicationPrivileges struct {
	AdditionalCapabilities []string `json:"additional_capabilities"`
	Devices                []string `json:"devices"`
}

// UpdateApplicationPrivileges REPLACES the application's additional capabilities and
// devices. Both lists are required; send an empty list to clear one.
//
//apidoc:tag applications/resources
//apidoc:title Update Privileges
//apidoc:order 10
func (h *Handler) UpdateApplicationPrivileges(w http.ResponseWriter, r *http.Request) {
	applicationID := chi.URLParam(r, "applicationId")
	var id pgtype.UUID
	if err := id.Scan(applicationID); err != nil {
		writeError(w, http.StatusBadRequest, "invalid application id")
		return
	}
	if !h.canAccessApplication(r, id) {
		writeError(w, http.StatusForbidden, "access denied")
		return
	}
	if _, err := h.appService.TargetApplication(r.Context(), h.queries, id, service.ChangePrivileges); err != nil {
		writeChangeError(w, r, err, "failed to update privileges")
		return
	}

	var req applicationPrivileges
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil || req.AdditionalCapabilities == nil || req.Devices == nil {
		writeError(w, http.StatusBadRequest, `invalid request body: expected {"additional_capabilities": [...], "devices": [...]}`)
		return
	}
	caps, devices, err := h.appService.SetPrivileges(r.Context(), h.queries, id, req.AdditionalCapabilities, req.Devices)
	if err != nil {
		writeChangeError(w, r, err, "failed to update privileges")
		return
	}
	h.markConfigChanged(r.Context(), id)
	h.audit(r, "application.privileges.update", "application", applicationID, map[string]any{
		"additional_capabilities": caps, "devices": devices,
	})
	writeJSON(w, http.StatusOK, applicationPrivileges{AdditionalCapabilities: caps, Devices: devices})
}
