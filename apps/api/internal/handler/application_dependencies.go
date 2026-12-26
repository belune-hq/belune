package handler

import (
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/belune-hq/belune/internal/depwait"
	"github.com/belune-hq/belune/internal/server/middleware"
	"github.com/belune-hq/belune/internal/service"
	"github.com/belune-hq/belune/internal/store"
	"github.com/belune-hq/belune/internal/store/generated"
)

// Application dependencies: "deploy me only after X is ready". An edge only ORDERS a
// deploy (the worker's deploy.wait_dependencies stage); it grants no access, exposes
// nothing and mounts nothing, so it is member-level like runtime settings, not
// admin + session like ports and host mounts.

type dependencyResponse struct {
	ID        string `json:"id"`
	Kind      string `json:"kind"`
	TargetID  string `json:"target_id"`
	Name      string `json:"name"`
	Condition string `json:"condition"`
	// TargetRunMode is the target application's run mode, "" for a database.
	TargetRunMode string `json:"target_run_mode"`
}

type dependentResponse struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type dependenciesResponse struct {
	Dependencies   []dependencyResponse `json:"dependencies"`
	TimeoutSeconds int                  `json:"timeout_seconds"`
	Dependents     []dependentResponse  `json:"dependents"`
}

// dependenciesView reads the whole response for one application.
func (h *Handler) dependenciesView(r *http.Request, app generated.Application) (dependenciesResponse, error) {
	ctx := r.Context()
	rows, err := h.queries.ListApplicationDependencies(ctx, app.ID)
	if err != nil {
		return dependenciesResponse{}, fmt.Errorf("listing dependencies: %w", err)
	}
	dependents, err := h.queries.ListApplicationDependents(ctx, app.ID)
	if err != nil {
		return dependenciesResponse{}, fmt.Errorf("listing dependents: %w", err)
	}
	out := dependenciesResponse{
		Dependencies:   make([]dependencyResponse, 0, len(rows)),
		TimeoutSeconds: service.EffectiveDependencyTimeout(app.DependencyTimeoutSeconds),
		Dependents:     make([]dependentResponse, 0, len(dependents)),
	}
	for _, d := range rows {
		resp := dependencyResponse{
			ID: uuidToString(d.ID), Condition: d.Condition,
			Name: d.TargetName, TargetRunMode: d.TargetRunMode,
		}
		if d.DependsOnApplicationID.Valid {
			resp.Kind, resp.TargetID = depwait.KindApplication, uuidToString(d.DependsOnApplicationID)
		} else {
			resp.Kind, resp.TargetID = depwait.KindDatabase, uuidToString(d.DependsOnDatabaseID)
		}
		out.Dependencies = append(out.Dependencies, resp)
	}
	for _, d := range dependents {
		out.Dependents = append(out.Dependents, dependentResponse{ID: uuidToString(d.ID), Name: d.Name})
	}
	return out, nil
}

//apidoc:tag applications/resources
//apidoc:title Get Application Dependencies
//apidoc:order 7
func (h *Handler) GetApplicationDependencies(w http.ResponseWriter, r *http.Request) {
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
		writeError(w, http.StatusNotFound, "application not found")
		return
	}
	view, err := h.dependenciesView(r, app)
	if err != nil {
		writeServerError(w, r, "failed to read dependencies", err)
		return
	}
	writeJSON(w, http.StatusOK, view)
}

type dependencyTarget struct {
	Kind     string `json:"kind"`
	TargetID string `json:"target_id"`
}

type updateDependenciesRequest struct {
	Dependencies []dependencyTarget `json:"dependencies"`
	// TimeoutSeconds is null for the default, or 10-1800.
	TimeoutSeconds *int `json:"timeout_seconds"`
}

// UpdateApplicationDependencies REPLACES the application's dependency list and wait
// timeout. The condition of each edge is derived from its target, never sent.
//
//apidoc:tag applications/resources
//apidoc:title Update Application Dependencies
//apidoc:order 8
func (h *Handler) UpdateApplicationDependencies(w http.ResponseWriter, r *http.Request) {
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
	app, err := h.appService.TargetApplication(ctx, h.queries, id, service.ChangeDependencies)
	if err != nil {
		writeChangeError(w, r, err, "failed to save dependencies")
		return
	}

	var req updateDependenciesRequest
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil || req.Dependencies == nil {
		writeError(w, http.StatusBadRequest, "invalid request body: expected {\"dependencies\": [...], \"timeout_seconds\": null}")
		return
	}
	in := service.DependenciesInput{TimeoutSeconds: req.TimeoutSeconds}
	for _, d := range req.Dependencies {
		in.Targets = append(in.Targets, service.DependencyTarget{Kind: d.Kind, TargetID: d.TargetID})
	}
	_ = in.CreatedBy.Scan(middleware.UserIDFromContext(ctx))

	var saved service.DependenciesResult
	err = store.WithTx(ctx, h.db, func(q *generated.Queries) error {
		var err error
		saved, err = h.appService.SetDependencies(ctx, q, id, in)
		return err
	})
	if err != nil {
		writeChangeError(w, r, err, "failed to save dependencies")
		return
	}

	list := make([]map[string]string, 0, len(saved.Dependencies))
	for _, d := range saved.Dependencies {
		list = append(list, map[string]string{"kind": d.Kind, "name": d.Name, "condition": d.Condition})
	}
	h.audit(r, "application.dependencies.update", "application", applicationID, map[string]any{
		"dependencies":    list,
		"timeout_seconds": saved.TimeoutSeconds,
	})

	fresh, err := h.queries.GetApplication(ctx, app.ID)
	if err != nil {
		writeServerError(w, r, "failed to read application", err)
		return
	}
	view, err := h.dependenciesView(r, fresh)
	if err != nil {
		writeServerError(w, r, "failed to read dependencies", err)
		return
	}
	writeJSON(w, http.StatusOK, view)
}

// refuseJob writes a 400 and returns true when the application is a job. what names the
// thing a job cannot have ("domains", "scheduled tasks").
func (h *Handler) refuseJob(w http.ResponseWriter, r *http.Request, id pgtype.UUID, what string) bool {
	app, err := h.queries.GetApplication(r.Context(), id)
	if err != nil || app.RunMode != depwait.RunModeJob {
		return false
	}
	writeError(w, http.StatusBadRequest, depwait.JobRefusal(what))
	return true
}
