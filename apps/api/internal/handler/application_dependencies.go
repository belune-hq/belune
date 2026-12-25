package handler

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/belune-hq/belune/internal/depwait"
	"github.com/belune-hq/belune/internal/server/middleware"
	"github.com/belune-hq/belune/internal/store"
	"github.com/belune-hq/belune/internal/store/generated"
)

// Application dependencies: "deploy me only after X is ready". An edge only ORDERS a
// deploy (the worker's deploy.wait_dependencies stage); it grants no access, exposes
// nothing and mounts nothing, so it is member-level like runtime settings, not
// admin + session like ports and host mounts.

const (
	maxDependencies          = 20
	defaultDependencyTimeout = 300
	minDependencyTimeout     = 10
	maxDependencyTimeout     = 1800
)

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

func effectiveDependencyTimeout(v pgtype.Int4) int {
	if v.Valid {
		return int(v.Int32)
	}
	return defaultDependencyTimeout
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
		TimeoutSeconds: effectiveDependencyTimeout(app.DependencyTimeoutSeconds),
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

// resolvedDependency is a validated target with the condition the server derived.
type resolvedDependency struct {
	kind      string
	appID     pgtype.UUID
	dbID      pgtype.UUID
	name      string
	condition string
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
	app, err := h.queries.GetApplication(r.Context(), id)
	if err != nil {
		writeError(w, http.StatusNotFound, "application not found")
		return
	}
	// A preview runs PR code and is rebuilt on every push; it neither waits on nor is
	// waited for. Previews are rows with a parent, and this route takes any id.
	if app.ParentApplicationID.Valid {
		writeError(w, http.StatusBadRequest, "preview deployments cannot have dependencies; add them to the parent application")
		return
	}

	var req updateDependenciesRequest
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil || req.Dependencies == nil {
		writeError(w, http.StatusBadRequest, "invalid request body: expected {\"dependencies\": [...], \"timeout_seconds\": null}")
		return
	}
	if len(req.Dependencies) > maxDependencies {
		writeError(w, http.StatusBadRequest, fmt.Sprintf("at most %d dependencies", maxDependencies))
		return
	}
	var timeout pgtype.Int4
	if req.TimeoutSeconds != nil {
		t := *req.TimeoutSeconds
		if t < minDependencyTimeout || t > maxDependencyTimeout {
			writeError(w, http.StatusBadRequest,
				fmt.Sprintf("timeout_seconds must be between %d and %d, or null for the default", minDependencyTimeout, maxDependencyTimeout))
			return
		}
		timeout = pgtype.Int4{Int32: int32(t), Valid: true}
	}

	ctx := r.Context()
	resolved := make([]resolvedDependency, 0, len(req.Dependencies))
	seen := map[string]bool{}
	for _, d := range req.Dependencies {
		var target pgtype.UUID
		if err := target.Scan(d.TargetID); err != nil {
			writeError(w, http.StatusBadRequest, fmt.Sprintf("invalid target_id %q", d.TargetID))
			return
		}
		key := d.Kind + ":" + uuidToString(target)
		if seen[key] {
			writeError(w, http.StatusBadRequest, "duplicate dependency: "+d.TargetID)
			return
		}
		seen[key] = true

		// One message for "missing" and "in another project": it must not reveal
		// whether a target exists elsewhere.
		notFound := fmt.Sprintf("%s %s was not found in this project", d.Kind, d.TargetID)
		switch d.Kind {
		case depwait.KindApplication:
			t, err := h.queries.GetApplication(ctx, target)
			if err != nil || t.ProjectID != app.ProjectID {
				writeError(w, http.StatusBadRequest, notFound)
				return
			}
			if t.ID == app.ID {
				writeError(w, http.StatusBadRequest, "an application cannot depend on itself")
				return
			}
			if t.ParentApplicationID.Valid {
				writeError(w, http.StatusBadRequest, fmt.Sprintf("%q is a preview deployment and cannot be a dependency", t.Name))
				return
			}
			resolved = append(resolved, resolvedDependency{
				kind: d.Kind, appID: t.ID, name: t.Name,
				condition: depwait.ConditionFor(d.Kind, t.RunMode),
			})
		case depwait.KindDatabase:
			t, err := h.queries.GetDatabase(ctx, target)
			if err != nil || t.ProjectID != app.ProjectID {
				writeError(w, http.StatusBadRequest, notFound)
				return
			}
			resolved = append(resolved, resolvedDependency{
				kind: d.Kind, dbID: t.ID, name: t.Name, condition: depwait.ConditionReady,
			})
		default:
			writeError(w, http.StatusBadRequest, fmt.Sprintf("kind must be %q or %q", depwait.KindApplication, depwait.KindDatabase))
			return
		}
	}

	if path, err := h.dependencyCycle(ctx, app, resolved); err != nil {
		writeServerError(w, r, "failed to check dependencies for a cycle", err)
		return
	} else if path != "" {
		writeError(w, http.StatusBadRequest, "dependency cycle: "+path)
		return
	}

	var createdBy pgtype.UUID
	_ = createdBy.Scan(middleware.UserIDFromContext(ctx))
	err = store.WithTx(ctx, h.db, func(q *generated.Queries) error {
		if err := q.DeleteApplicationDependencies(ctx, app.ID); err != nil {
			return fmt.Errorf("clearing dependencies: %w", err)
		}
		for _, d := range resolved {
			if _, err := q.InsertApplicationDependency(ctx, generated.InsertApplicationDependencyParams{
				ApplicationID:          app.ID,
				DependsOnApplicationID: d.appID,
				DependsOnDatabaseID:    d.dbID,
				Condition:              d.condition,
				CreatedBy:              createdBy,
			}); err != nil {
				return fmt.Errorf("adding dependency on %s: %w", d.name, err)
			}
		}
		return q.SetApplicationDependencyTimeout(ctx, generated.SetApplicationDependencyTimeoutParams{
			ID: app.ID, DependencyTimeoutSeconds: timeout,
		})
	})
	if err != nil {
		writeServerError(w, r, "failed to save dependencies", err)
		return
	}

	list := make([]map[string]string, 0, len(resolved))
	for _, d := range resolved {
		list = append(list, map[string]string{"kind": d.kind, "name": d.name, "condition": d.condition})
	}
	h.audit(r, "application.dependencies.update", "application", applicationID, map[string]any{
		"dependencies":    list,
		"timeout_seconds": effectiveDependencyTimeout(timeout),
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

// dependencyCycle returns the cycle ("api → worker → api") the proposed list would
// create over application→application edges, or "" when there is none. It reads the
// project's EXISTING edges, so a cycle that closes through rows this request does not
// touch is found; this application's own existing edges are dropped first, because the
// request replaces them. Databases are sinks and cannot be part of a cycle.
func (h *Handler) dependencyCycle(ctx context.Context, app generated.Application, proposed []resolvedDependency) (string, error) {
	edgeRows, err := h.queries.ListProjectApplicationEdges(ctx, app.ProjectID)
	if err != nil {
		return "", err
	}
	edges := map[string][]string{}
	nodes := map[string]bool{}
	appKey := uuidToString(app.ID)
	for _, e := range edgeRows {
		from, to := uuidToString(e.ApplicationID), uuidToString(e.DependsOnApplicationID)
		if from == appKey {
			continue
		}
		edges[from] = append(edges[from], to)
		nodes[from], nodes[to] = true, true
	}
	for _, d := range proposed {
		if d.kind != depwait.KindApplication {
			continue
		}
		to := uuidToString(d.appID)
		edges[appKey] = append(edges[appKey], to)
		nodes[appKey], nodes[to] = true, true
	}
	// A network child waits for its parent without a stored row. app carries this
	// application's own (possibly proposed) parent; the others are read.
	network, err := h.queries.ListProjectNetworkEdges(ctx, app.ProjectID)
	if err != nil {
		return "", err
	}
	addEdge := func(from string, parent pgtype.UUID) {
		to := uuidToString(parent)
		edges[from] = append(edges[from], to)
		nodes[from], nodes[to] = true, true
	}
	for _, e := range network {
		if from := uuidToString(e.ID); from != appKey {
			addEdge(from, e.NetworkParentID)
		}
	}
	if app.NetworkParentID.Valid {
		addEdge(appKey, app.NetworkParentID)
	}
	if len(edges[appKey]) == 0 {
		return "", nil
	}
	order := make([]string, 0, len(nodes))
	for n := range nodes {
		order = append(order, n)
	}
	sort.Strings(order)
	// Start from this application: any NEW cycle passes through it.
	path := depwait.FindCycle(append([]string{appKey}, order...), edges)
	if path == nil {
		return "", nil
	}
	names := make([]string, 0, len(path))
	for _, id := range path {
		var u pgtype.UUID
		_ = u.Scan(id)
		a, err := h.queries.GetApplication(ctx, u)
		if err != nil {
			names = append(names, id)
			continue
		}
		names = append(names, a.Name)
	}
	return depwait.FormatCycle(names), nil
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
