package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"

	"github.com/hibiken/asynq"

	"github.com/belune-hq/belune/internal/composeimport"
	"github.com/belune-hq/belune/internal/netshare"
	"github.com/belune-hq/belune/internal/quota"
	"github.com/belune-hq/belune/internal/server/middleware"
	"github.com/belune-hq/belune/internal/service"
	"github.com/belune-hq/belune/internal/store"
	"github.com/belune-hq/belune/internal/store/generated"
)

type composeApplyRequest struct {
	composePlanRequest
	// Choices maps a plan item id to one of that item's option ids.
	Choices    map[string]string `json:"choices"`
	PlanDigest string            `json:"plan_digest"`
	// Allowlists are the addresses or CIDR blocks allowed to reach a port answered
	// "public", keyed by that port's item id.
	Allowlists map[string][]string `json:"allowlists"`
}

type composeApplyResponse struct {
	ProjectID       string                     `json:"project_id"`
	Applications    []service.ImportedResource `json:"applications"`
	Databases       []service.ImportedResource `json:"databases"`
	DeployScheduled bool                       `json:"deploy_scheduled"`
	// Message says what to do when nothing was scheduled.
	Message string `json:"message,omitempty"`
}

// ApplyComposeImport plans the file again and writes what the plan of the chosen
// answers says, all of it or none, then schedules the deploys. ⛔ Never log the
// request, the plan or any value from them: they carry the user's secrets.
//
//apidoc:tag projects/import
//apidoc:title Apply Compose Import
//apidoc:order 2
func (h *Handler) ApplyComposeImport(w http.ResponseWriter, r *http.Request) {
	var req composeApplyRequest
	if !decodeCompose(w, r, &req) {
		return
	}
	userID, ok := callerUUID(r.Context())
	if !ok {
		writeError(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	planned, release, ok := h.planCompose(w, r, req.composePlanRequest, req.Allowlists)
	if !ok {
		return
	}
	defer release()

	digest, err := planDigest(planned.offered)
	if err != nil {
		writeServerError(w, r, "failed to plan the import", err)
		return
	}
	if digest != req.PlanDigest {
		writeError(w, http.StatusConflict, "the server has changed since this plan was made; review it again")
		return
	}

	role := middleware.RoleFromContext(r.Context())
	choices := req.Choices
	if choices == nil {
		choices = map[string]string{}
	}
	plan, err := composeimport.BuildPlan(planned.project, planned.input, role, planned.facts, choices)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if plan.Blocking {
		writeError(w, http.StatusBadRequest, blockedMessage(plan))
		return
	}
	if service.ImportNeedsAdmin(plan) && middleware.TokenIDFromContext(r.Context()) != "" {
		writeError(w, http.StatusForbidden, "an import that needs admin grants must be made from a signed-in session")
		return
	}

	params := service.ComposeImportParams{
		Plan: plan, Compose: req.Compose,
		ProjectID: planned.projectID, ProjectName: req.ProjectName,
		UserID: userID, Role: role,
		BeluneDir: h.cfg.BeluneDir, Capabilities: h.capabilitySet(r), Aliases: planned.facts.AliasesSupported,
	}
	if !params.ProjectID.Valid {
		if params.ServerID, err = h.serverSvc.LocalServerID(r.Context()); err != nil {
			writeServerError(w, r, "failed to create project", err)
			return
		}
	}
	var res service.ComposeImportResult
	if err := store.WithTx(r.Context(), h.db, func(q *generated.Queries) error {
		var err error
		res, err = h.appService.ImportCompose(r.Context(), q, h.dbService, params)
		return err
	}); err != nil {
		writeImportError(w, r, err)
		return
	}

	// Everything is saved from here on. A queue that cannot be reached is not a
	// failed import: it is one the user deploys by hand.
	scheduled := h.scheduleImport(res)
	for _, id := range res.PortApps {
		h.appService.SyncPortProxy(id)
	}
	projectID := uuidToString(res.ProjectID)
	h.audit(r, "compose_import", "project", projectID, map[string]any{
		"new_project": res.NewProject, "applications": len(res.Applications),
		"databases": len(res.Databases), "source_ref": res.SourceRef,
	})

	out := composeApplyResponse{
		ProjectID: projectID, DeployScheduled: scheduled,
		Applications: append([]service.ImportedResource{}, res.Applications...),
		Databases:    append([]service.ImportedResource{}, res.Databases...),
	}
	if !scheduled {
		out.Message = "everything was saved, but its deployment could not be scheduled. Deploy the applications by hand. " +
			"A database that stays in Creating was never started: delete it and add it again."
	}
	writeJSON(w, http.StatusCreated, out)
}

// scheduleImport queues each database's provisioning and the task that deploys
// the applications once the databases run. false: something was not queued.
func (h *Handler) scheduleImport(res service.ComposeImportResult) bool {
	projectID := uuidToString(res.ProjectID)
	enqueue := func(task *asynq.Task, queue string) bool {
		if _, err := h.asynq.Enqueue(task, asynq.Queue(queue)); err != nil {
			slog.Error("compose import: failed to enqueue", "task", task.Type(), "project_id", projectID, "error", err)
			return false
		}
		return true
	}
	ok := true
	databaseIDs := []string{}
	for i, id := range res.DatabaseIDs {
		databaseIDs = append(databaseIDs, uuidToString(id))
		queued := false
		if task, err := service.NewProvisionDBTask(id); err != nil {
			slog.Error("compose import: failed to build the provision task", "error", err)
		} else {
			queued = enqueue(task, "critical")
		}
		// res.Databases is in the same order; the slice is shared with the caller.
		res.Databases[i].Scheduled = &queued
		ok = queued && ok
	}
	if len(res.Applications) == 0 {
		return ok
	}
	appIDs := []string{}
	for _, a := range res.Applications {
		appIDs = append(appIDs, a.ID)
	}
	payload, err := json.Marshal(map[string]any{"project_id": projectID, "database_ids": databaseIDs, "app_ids": appIDs})
	if err != nil {
		slog.Error("compose import: failed to build the finalize task", "error", err)
		return false
	}
	return enqueue(asynq.NewTask("template:finalize", payload), "default") && ok
}

// blockedMessage names what stands in the way of the chosen selection.
func blockedMessage(plan *composeimport.Plan) string {
	included, kinds := plan.Selection()
	refused := composeimport.Refusals(plan.Items, included, kinds)
	var parts []string
	for i, it := range refused {
		if i == 5 {
			parts = append(parts, fmt.Sprintf("and %d more", len(refused)-i))
			break
		}
		msg := it.Message
		if it.Service != "" {
			msg = it.Service + ": " + msg
		}
		parts = append(parts, msg)
	}
	return "the import cannot go ahead: " + strings.Join(parts, "; ")
}

// writeImportError answers for a rolled-back import, naming the service when one
// write was the cause.
func writeImportError(w http.ResponseWriter, r *http.Request, err error) {
	prefix := ""
	var forService *service.ImportServiceError
	if errors.As(err, &forService) {
		prefix = fmt.Sprintf("service %q: ", forService.Service)
	}
	var (
		refusal  *service.RefusalError
		shared   *netshare.RefusalError
		process  *service.ProcessTypeValidationError
		domain   *service.DomainTakenError
		exceeded *quota.ExceededError
	)
	switch {
	case errors.As(err, &refusal):
		writeError(w, refusal.Status, prefix+refusal.Message)
	case errors.As(err, &shared):
		writeError(w, http.StatusBadRequest, prefix+shared.Error())
	case errors.As(err, &process):
		writeError(w, http.StatusBadRequest, prefix+process.Msg)
	case errors.As(err, &domain):
		writeError(w, http.StatusConflict, prefix+domain.Error())
	case errors.As(err, &exceeded):
		writeError(w, exceeded.HTTPStatus(), exceeded.Error())
	case errors.Is(err, context.DeadlineExceeded):
		writeError(w, http.StatusServiceUnavailable, "the import took too long and nothing was saved; try again")
	default:
		if status, msg, ok := adoptRefusal(err); ok {
			writeError(w, status, prefix+msg)
			return
		}
		// ⚠️ Not the service-layer error's own text: it may quote a value.
		writeServerError(w, r, "failed to import; nothing was saved", err)
	}
}
