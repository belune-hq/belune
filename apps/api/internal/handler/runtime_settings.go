package handler

import (
	"bytes"
	"encoding/json"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/belune-hq/belune/internal/runtimesettings"
	"github.com/belune-hq/belune/internal/store/generated"
)

// GetApplicationRuntimeSettings returns the application's runtime settings.
//
//apidoc:tag applications/resources
//apidoc:title Get Runtime Settings
//apidoc:order 5
func (h *Handler) GetApplicationRuntimeSettings(w http.ResponseWriter, r *http.Request) {
	var id pgtype.UUID
	if err := id.Scan(chi.URLParam(r, "applicationId")); err != nil {
		writeError(w, http.StatusBadRequest, "invalid application id")
		return
	}
	if !h.canAccessApplication(r, id) {
		writeError(w, http.StatusForbidden, "access denied")
		return
	}
	app, err := h.queries.GetApplication(r.Context(), id)
	if err != nil {
		writeServerError(w, r, "failed to read application", err)
		return
	}
	writeJSON(w, http.StatusOK, runtimeSettingsJSON(app.RuntimeSettings))
}

// UpdateApplicationRuntimeSettings REPLACES the whole settings document.
//
// Its own endpoint, not fields on PUT …/runtime: that handler replaces both of its
// fields on every call, so any client still sending the old two-field body would
// silently wipe these. Unknown keys are a 400 for the same reason in reverse: a
// typo (`shm_size`) must not be a quiet no-op.
//
// Open to any project member, like PUT …/runtime — see the runtimesettings
// package comment for why nothing here needs admin.
//
//apidoc:tag applications/resources
//apidoc:title Update Runtime Settings
//apidoc:order 6
func (h *Handler) UpdateApplicationRuntimeSettings(w http.ResponseWriter, r *http.Request) {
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

	var req runtimesettings.Settings
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body: "+err.Error())
		return
	}
	app, err := h.queries.GetApplication(r.Context(), id)
	if err != nil {
		writeServerError(w, r, "failed to read application", err)
		return
	}
	if err := runtimesettings.Validate(req, app.MemoryLimit); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	if len(req.ExtraHosts) > 0 && h.refuseChild(w, r, app, "extra hosts",
		"Docker allows none on a shared network; remove them (names resolve as they do in %s)") {
		return
	}

	var buf bytes.Buffer
	if err := json.NewEncoder(&buf).Encode(req); err != nil {
		writeServerError(w, r, "failed to encode runtime settings", err)
		return
	}
	doc := bytes.TrimSpace(buf.Bytes())
	if err := h.queries.SetApplicationRuntimeSettings(r.Context(), generated.SetApplicationRuntimeSettingsParams{ID: id, RuntimeSettings: doc}); err != nil {
		writeServerError(w, r, "failed to update runtime settings", err)
		return
	}

	h.markConfigChanged(r.Context(), id)
	var details map[string]any
	_ = json.Unmarshal(doc, &details)
	h.audit(r, "update_application_runtime_settings", "application", applicationID, details)
	writeJSON(w, http.StatusOK, json.RawMessage(doc))
}
