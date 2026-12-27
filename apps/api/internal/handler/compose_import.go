package handler

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"

	"github.com/compose-spec/compose-go/v2/types"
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
	// Choices maps a plan item id to one of that item's option ids. Sent to the
	// plan route, even empty, it adds the plan of those answers as "resolved".
	Choices map[string]string `json:"choices"`
	// Allowlists are the addresses or CIDR blocks allowed to reach a port answered
	// "public", keyed by that port's item id.
	Allowlists map[string][]string `json:"allowlists"`
}

// composePlanResponse is the plan and the digest apply wants back, so what is
// applied is what was reviewed.
type composePlanResponse struct {
	*composeimport.Plan
	Digest string `json:"digest"`
	// Resolved previews the answers sent. It is not part of the digest.
	Resolved *composeResolved `json:"resolved,omitempty"`
}

// composeResolved is the plan under a selection. Some refusals exist only once an
// answer is chosen.
type composeResolved struct {
	Services []composeimport.PlannedService `json:"services"`
	Items    []composeimport.PlanItem       `json:"items"`
	Blocking bool                           `json:"blocking"`
	// Refusals are the refusals that apply to the selected services and kinds.
	Refusals []composeimport.PlanItem `json:"refusals"`
}

func planDigest(plan *composeimport.Plan) (string, error) {
	body, err := json.Marshal(plan)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(body)
	return hex.EncodeToString(sum[:]), nil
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
	if !decodeCompose(w, r, &req) {
		return
	}
	planned, release, ok := h.planCompose(w, r, req)
	if !ok {
		return
	}
	defer release()
	digest, err := planDigest(planned.offered)
	if err != nil {
		writeServerError(w, r, "failed to plan the import", err)
		return
	}
	out := composePlanResponse{Plan: planned.offered, Digest: digest}
	if req.Choices != nil {
		plan, err := composeimport.BuildPlan(planned.project, planned.input, middleware.RoleFromContext(r.Context()), planned.facts, req.Choices)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		out.Resolved = &composeResolved{
			Services: plan.Services, Items: plan.Items, Blocking: plan.Blocking,
			Refusals: append([]composeimport.PlanItem{}, refusals(plan)...),
		}
	}
	writeJSON(w, http.StatusOK, out)
}

func decodeCompose(w http.ResponseWriter, r *http.Request, into any) bool {
	if err := json.NewDecoder(r.Body).Decode(into); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeError(w, http.StatusBadRequest, "the request is larger than 1 MiB")
			return false
		}
		writeError(w, http.StatusBadRequest, "invalid request body")
		return false
	}
	return true
}

// composePlanning is what both routes work from.
type composePlanning struct {
	projectID pgtype.UUID // invalid: a new project
	input     composeimport.Input
	project   *types.Project
	facts     composeimport.Facts
	offered   *composeimport.Plan // under every default
}

// planCompose checks the caller may target the project and plans the file under
// its defaults. When ok, the caller holds a planning slot until it calls release:
// a request that timed out is still using the CPU. Otherwise it has answered.
func (h *Handler) planCompose(w http.ResponseWriter, r *http.Request, req composePlanRequest) (out composePlanning, release func(), ok bool) {
	var projectID pgtype.UUID
	if req.ProjectID != "" {
		if err := projectID.Scan(req.ProjectID); err != nil {
			writeError(w, http.StatusBadRequest, "invalid project id")
			return out, nil, false
		}
		// The project arrives in the body, so no route middleware has seen it.
		// canAccessProject also enforces a pinned token's project.
		if !h.canAccessProject(r, projectID) {
			writeError(w, http.StatusNotFound, "project not found")
			return out, nil, false
		}
		if _, err := h.queries.GetProject(r.Context(), projectID); err != nil {
			writeError(w, http.StatusNotFound, "project not found")
			return out, nil, false
		}
	} else if middleware.TokenPinnedFromContext(r.Context()) {
		writeError(w, http.StatusForbidden, "access denied")
		return out, nil, false
	}

	in := composeimport.Input{
		Compose: req.Compose, Env: req.Env, Files: req.Files, Profiles: req.Profiles,
		ProjectName: req.ProjectName, BeluneDir: h.cfg.BeluneDir, Allowlists: req.Allowlists,
	}
	release, ok = acquireComposeSlot()
	if !ok {
		writeError(w, http.StatusTooManyRequests, "another Compose import is being planned; try again in a moment")
		return out, nil, false
	}
	fail := func(status int, msg string) (composePlanning, func(), bool) {
		release()
		writeError(w, status, msg)
		return composePlanning{}, nil, false
	}

	project, err := composeimport.Load(r.Context(), in)
	if err != nil {
		return fail(http.StatusBadRequest, err.Error())
	}
	facts, err := h.appService.ComposeFacts(r.Context(), projectID, project)
	if errors.Is(err, service.ErrDockerProbe) {
		slog.Error("compose plan: Docker probe failed", "error", err)
		return fail(http.StatusServiceUnavailable, service.ErrDockerProbe.Error())
	}
	if err != nil {
		release()
		writeServerError(w, r, "failed to plan the import", err)
		return composePlanning{}, nil, false
	}
	plan, err := composeimport.BuildPlan(project, in, middleware.RoleFromContext(r.Context()), facts, nil)
	if err != nil {
		return fail(http.StatusBadRequest, err.Error())
	}
	return composePlanning{projectID: projectID, input: in, project: project, facts: facts, offered: plan}, release, true
}
