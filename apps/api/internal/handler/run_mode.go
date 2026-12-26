package handler

import (
	"encoding/json"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/belune-hq/belune/internal/service"
	"github.com/belune-hq/belune/internal/store"
	"github.com/belune-hq/belune/internal/store/generated"
)

type updateRunModeRequest struct {
	RunMode           string `json:"run_mode"`
	JobTimeoutSeconds *int   `json:"job_timeout_seconds"`
}

type runModeResponse struct {
	RunMode           string `json:"run_mode"`
	JobTimeoutSeconds int    `json:"job_timeout_seconds"`
	// Note says when the change takes effect, so a client need not hard-code it.
	Note string `json:"note"`
}

// UpdateApplicationRunMode switches an application between a service (runs
// continuously) and a job (runs one container to completion on every deploy).
//
// Member-level like runtime settings: it changes what a deploy does with the
// application's own container, and grants no access. Nothing is stopped here; the change
// applies on the next deploy.
//
//apidoc:tag applications/resources
//apidoc:title Update Run Mode
//apidoc:order 9
func (h *Handler) UpdateApplicationRunMode(w http.ResponseWriter, r *http.Request) {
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
	ctx := r.Context()
	if _, err := h.appService.TargetApplication(ctx, h.queries, id, service.ChangeRunMode); err != nil {
		writeChangeError(w, r, err, "failed to update the run mode")
		return
	}

	var req updateRunModeRequest
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body: expected {\"run_mode\": \"service\"|\"job\", \"job_timeout_seconds\": null}")
		return
	}
	var timeout int
	err := store.WithTx(ctx, h.db, func(q *generated.Queries) error {
		var err error
		timeout, err = h.appService.SetRunMode(ctx, q, id, req.RunMode, req.JobTimeoutSeconds)
		return err
	})
	if err != nil {
		writeChangeError(w, r, err, "failed to update the run mode")
		return
	}
	h.markConfigChanged(ctx, id)
	h.audit(r, "application.run_mode.update", "application", applicationID, map[string]any{
		"run_mode": req.RunMode, "job_timeout_seconds": timeout,
	})
	writeJSON(w, http.StatusOK, runModeResponse{
		RunMode:           req.RunMode,
		JobTimeoutSeconds: timeout,
		Note:              "takes effect on the next deploy; nothing was stopped",
	})
}
