package handler

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/belune-hq/belune/internal/depwait"
	"github.com/belune-hq/belune/internal/store"
	"github.com/belune-hq/belune/internal/store/generated"
	"github.com/belune-hq/belune/internal/worker"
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

func effectiveJobTimeout(v pgtype.Int4) int {
	if v.Valid {
		return int(v.Int32)
	}
	return 900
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
	app, err := h.queries.GetApplication(ctx, id)
	if err != nil {
		writeError(w, http.StatusNotFound, "application not found")
		return
	}
	if app.ParentApplicationID.Valid {
		writeError(w, http.StatusBadRequest, "a preview deployment is always a service")
		return
	}

	var req updateRunModeRequest
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body: expected {\"run_mode\": \"service\"|\"job\", \"job_timeout_seconds\": null}")
		return
	}
	if req.RunMode != depwait.RunModeService && req.RunMode != depwait.RunModeJob {
		writeError(w, http.StatusBadRequest, `run_mode must be "service" or "job"`)
		return
	}
	var timeout pgtype.Int4
	if req.JobTimeoutSeconds != nil {
		t := *req.JobTimeoutSeconds
		if t < worker.MinJobTimeoutSeconds || t > worker.MaxJobTimeoutSeconds {
			writeError(w, http.StatusBadRequest, fmt.Sprintf("job_timeout_seconds must be between %d and %d, or null for the default",
				worker.MinJobTimeoutSeconds, worker.MaxJobTimeoutSeconds))
			return
		}
		timeout = pgtype.Int4{Int32: int32(t), Valid: true}
	}

	if req.RunMode == depwait.RunModeJob && app.RunMode != depwait.RunModeJob {
		if reasons, err := h.jobBlockers(r, app); err != nil {
			writeServerError(w, r, "failed to check whether this application can become a job", err)
			return
		} else if len(reasons) > 0 {
			// Every reason at once: fixing them one 400 at a time is a bad loop.
			writeError(w, http.StatusBadRequest, "cannot become a job: "+strings.Join(reasons, "; "))
			return
		}
	}

	err = store.WithTx(ctx, h.db, func(q *generated.Queries) error {
		if err := q.SetApplicationRunMode(ctx, generated.SetApplicationRunModeParams{
			ID: id, RunMode: req.RunMode, JobTimeoutSeconds: timeout,
		}); err != nil {
			return err
		}
		// Dependents wait for the right thing from now on: ready <-> completed.
		return q.RederiveDependencyConditions(ctx, generated.RederiveDependencyConditionsParams{
			DependsOnApplicationID: id,
			Condition:              depwait.ConditionFor(depwait.KindApplication, req.RunMode),
		})
	})
	if err != nil {
		writeServerError(w, r, "failed to update the run mode", err)
		return
	}
	h.markConfigChanged(ctx, id)
	h.audit(r, "application.run_mode.update", "application", applicationID, map[string]any{
		"run_mode": req.RunMode, "job_timeout_seconds": effectiveJobTimeout(timeout),
	})
	writeJSON(w, http.StatusOK, runModeResponse{
		RunMode:           req.RunMode,
		JobTimeoutSeconds: effectiveJobTimeout(timeout),
		Note:              "takes effect on the next deploy; nothing was stopped",
	})
}

// jobBlockers lists everything that stops a service from becoming a job.
func (h *Handler) jobBlockers(r *http.Request, app generated.Application) ([]string, error) {
	ctx := r.Context()
	var reasons []string

	domains, err := h.queries.ListDomainsByApplication(ctx, app.ID)
	if err != nil {
		return nil, err
	}
	if len(domains) > 0 {
		reasons = append(reasons, fmt.Sprintf("it has %d domain(s); remove them first", len(domains)))
	}
	ports, err := h.queries.ListApplicationPorts(ctx, app.ID)
	if err != nil {
		return nil, err
	}
	if len(ports) > 0 {
		reasons = append(reasons, fmt.Sprintf("it publishes %d TCP/UDP port(s); remove them first", len(ports)))
	}
	types, err := h.queries.ListProcessTypesByApplication(ctx, app.ID)
	if err != nil {
		return nil, err
	}
	for _, t := range types {
		if !t.Routable {
			reasons = append(reasons, fmt.Sprintf("it has an extra process type %q; delete it first", t.Name))
		} else if t.Replicas != 1 {
			reasons = append(reasons, fmt.Sprintf("its %q process type runs %d replicas; set it to 1 first", t.Name, t.Replicas))
		}
	}
	tasks, err := h.queries.ListScheduledTasksForApplication(ctx, app.ID)
	if err != nil {
		return nil, err
	}
	if len(tasks) > 0 {
		reasons = append(reasons, fmt.Sprintf("it has %d scheduled task(s), which run inside a running container; delete them first", len(tasks)))
	}
	if app.PreviewBranchPattern.Valid && app.PreviewBranchPattern.String != "" {
		reasons = append(reasons, "previews are enabled; turn them off first")
	}
	parent, children, err := h.sharedNetwork(ctx, app)
	if err != nil {
		return nil, err
	}
	if parent != nil || len(children) > 0 {
		reasons = append(reasons, "it shares its network with another application; clear the network parent first")
	}
	return reasons, nil
}
