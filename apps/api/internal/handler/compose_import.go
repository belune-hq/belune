package handler

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/belune-hq/belune/internal/composeimport"
	"github.com/belune-hq/belune/internal/server/middleware"
	"github.com/belune-hq/belune/internal/service"
)

type composePlanRequest struct {
	Compose     string            `json:"compose"`
	Env         string            `json:"env"`
	Files       map[string]string `json:"files"` // keyed by the path as written in the compose file
	Profiles    []string          `json:"profiles"`
	ProjectID   string            `json:"project_id"` // target existing project; empty = a new one
	ProjectName string            `json:"project_name"`
}

// PlanComposeImport reads a Docker Compose file and says what importing it would
// create. It writes nothing, so there is no audit row. ⛔ Never log the request or
// the plan: both carry the user's secrets.
//
//apidoc:tag projects/import
//apidoc:title Plan Compose Import
//apidoc:order 1
func (h *Handler) PlanComposeImport(w http.ResponseWriter, r *http.Request) {
	var req composePlanRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeError(w, http.StatusBadRequest, "the request is larger than 1 MiB")
			return
		}
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}

	var projectID pgtype.UUID
	if req.ProjectID != "" {
		if err := projectID.Scan(req.ProjectID); err != nil {
			writeError(w, http.StatusBadRequest, "invalid project id")
			return
		}
		// The project arrives in the body, so no route middleware has seen it.
		// canAccessProject also enforces a pinned token's project.
		if !h.canAccessProject(r, projectID) {
			writeError(w, http.StatusNotFound, "project not found")
			return
		}
		if _, err := h.queries.GetProject(r.Context(), projectID); err != nil {
			writeError(w, http.StatusNotFound, "project not found")
			return
		}
	} else if middleware.TokenPinnedFromContext(r.Context()) {
		writeError(w, http.StatusForbidden, "access denied")
		return
	}

	in := composeimport.Input{
		Compose: req.Compose, Env: req.Env, Files: req.Files, Profiles: req.Profiles,
		ProjectName: req.ProjectName, BeluneDir: h.cfg.BeluneDir,
	}
	// Held until this function returns, not until the response is sent: a request
	// that timed out is still using the CPU.
	release, ok := acquireComposeSlot()
	if !ok {
		writeError(w, http.StatusTooManyRequests, "another Compose import is being planned; try again in a moment")
		return
	}
	defer release()

	project, err := composeimport.Load(r.Context(), in)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	facts, err := h.appService.ComposeFacts(r.Context(), projectID, project)
	if errors.Is(err, service.ErrDockerProbe) {
		slog.Error("compose plan: Docker probe failed", "error", err)
		writeError(w, http.StatusServiceUnavailable, service.ErrDockerProbe.Error())
		return
	}
	if err != nil {
		writeServerError(w, r, "failed to plan the import", err)
		return
	}
	plan, err := composeimport.BuildPlan(project, in, middleware.RoleFromContext(r.Context()), facts)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, plan)
}
