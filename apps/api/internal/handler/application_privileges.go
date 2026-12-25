package handler

import (
	"encoding/json"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/belune-hq/belune/internal/privileges"
	"github.com/belune-hq/belune/internal/store/generated"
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
	app, err := h.queries.GetApplication(r.Context(), id)
	if err != nil {
		writeError(w, http.StatusNotFound, "application not found")
		return
	}
	// A preview runs untrusted PR code. Previews do not inherit these, but this route
	// takes any application id.
	if app.ParentApplicationID.Valid {
		writeError(w, http.StatusBadRequest, "preview deployments cannot be given capabilities or devices")
		return
	}

	var req applicationPrivileges
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil || req.AdditionalCapabilities == nil || req.Devices == nil {
		writeError(w, http.StatusBadRequest, `invalid request body: expected {"additional_capabilities": [...], "devices": [...]}`)
		return
	}
	var problems []string
	caps, capErr := privileges.NormaliseCapabilities(req.AdditionalCapabilities)
	if capErr != nil {
		problems = append(problems, capErr.Error())
	}
	devices, devErr := privileges.NormaliseDevices(req.Devices)
	if devErr != nil {
		problems = append(problems, devErr.Error())
	}
	if len(problems) > 0 {
		writeError(w, http.StatusBadRequest, strings.Join(problems, "; "))
		return
	}

	if err := h.queries.SetApplicationPrivileges(r.Context(), generated.SetApplicationPrivilegesParams{
		ID: id, AdditionalCapabilities: caps, Devices: devices,
	}); err != nil {
		writeServerError(w, r, "failed to update privileges", err)
		return
	}
	h.markConfigChanged(r.Context(), id)
	h.audit(r, "application.privileges.update", "application", applicationID, map[string]any{
		"additional_capabilities": caps, "devices": devices,
	})
	writeJSON(w, http.StatusOK, applicationPrivileges{AdditionalCapabilities: caps, Devices: devices})
}
