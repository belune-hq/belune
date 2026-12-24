package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/hibiken/asynq"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/belune-hq/belune/internal/instances"
	"github.com/belune-hq/belune/internal/store/generated"
)

// Reattaching: a container that joins another's network keeps the namespace it
// STARTED in. When the parent is recreated or restarted the child keeps the old,
// dead one: "running", with no network, and nothing reports it. So every start of a
// parent recreates the children inside it.

// Reattach is one child of a parent that just started.
type Reattach struct {
	Child    generated.Application
	Instance generated.ApplicationInstance
	// Skipped says why no task was enqueued; "" when one was (or already is queued).
	Skipped string
	Err     error
}

// NewReattachTask is the reload-instance task for a child. Its own TaskID, so the
// parent's deploy and the event watcher firing together make one task, and a failed
// Reload that asynq archived under the Reload id cannot block it. The handler never
// fails a reattach, so only a crash mid-task retries it.
func NewReattachTask(appID, instanceID pgtype.UUID) (*asynq.Task, []asynq.Option, error) {
	body, err := json.Marshal(ReloadInstancePayload{
		ApplicationID: appID.String(), InstanceID: instanceID.String(), Reattach: true,
	})
	if err != nil {
		return nil, nil, fmt.Errorf("marshal reattach payload: %w", err)
	}
	return asynq.NewTask(TypeReloadInstance, body), []asynq.Option{
		asynq.MaxRetry(3),
		asynq.TaskID("reattach-instance-" + instanceID.String()),
	}, nil
}

// ReattachChildren enqueues a recreate for every child running inside parentID's
// network. A child with a deploy in flight is skipped (that deploy creates its
// container against the current parent), and so is one never deployed successfully.
func ReattachChildren(ctx context.Context, q *generated.Queries, enq TaskEnqueuer, parentID pgtype.UUID, extra ...asynq.Option) ([]Reattach, error) {
	children, err := q.ListNetworkChildren(ctx, parentID)
	if err != nil {
		return nil, fmt.Errorf("listing network children: %w", err)
	}
	var out []Reattach
	for _, c := range children {
		// Only what is actually inside. A child that has the setting but has not
		// deployed with it yet is on its own network and cannot be stranded.
		if c.NetworkJoinedID != parentID {
			continue
		}
		r := Reattach{Child: c}
		r.Skipped, r.Instance, r.Err = enqueueReattach(ctx, q, enq, c, extra)
		out = append(out, r)
	}
	return out, nil
}

func enqueueReattach(ctx context.Context, q *generated.Queries, enq TaskEnqueuer, c generated.Application, extra []asynq.Option) (skipped string, inst generated.ApplicationInstance, err error) {
	inflight, err := q.ListApplicationDeploymentStates(ctx, c.ID)
	if err != nil {
		return "", inst, fmt.Errorf("listing deployments: %w", err)
	}
	if len(inflight) > 0 {
		return "it is being deployed", inst, nil
	}
	if _, err := q.GetLatestSuccessfulDeployment(ctx, c.ID); errors.Is(err, pgx.ErrNoRows) {
		return "it has no successful deployment", inst, nil
	} else if err != nil {
		return "", inst, fmt.Errorf("reading the latest deployment: %w", err)
	}
	rows, err := q.ListRoutableInstancesByApplication(ctx, c.ID)
	if err != nil {
		return "", inst, fmt.Errorf("listing instances: %w", err)
	}
	if len(rows) == 0 {
		return "", inst, instances.ErrNoInstance
	}
	if enq == nil {
		return "", rows[0], errors.New("no task queue is configured")
	}
	task, opts, err := NewReattachTask(c.ID, rows[0].ID)
	if err != nil {
		return "", rows[0], err
	}
	if _, err := enq.Enqueue(task, append(opts, extra...)...); err != nil && !errors.Is(err, asynq.ErrTaskIDConflict) {
		return "", rows[0], fmt.Errorf("enqueue: %w", err)
	}
	return "", rows[0], nil
}

const (
	// defaultReattachTimeout bounds how long a parent's deploy waits for its
	// children, inside the task's remaining budget.
	defaultReattachTimeout = 5 * time.Minute
	// reattachRounds bounds recreating a child whose parent keeps restarting under
	// it; the next start of the parent triggers again anyway.
	reattachRounds = 3
)

// reattachChildren is the deploy.reattach_children stage: after the parent passed
// its health gate, recreate every child and wait for each to be up IN THE NEW
// namespace. A child that does not recover fails the deploy and is named.
func (h *TaskHandler) reattachChildren(ctx context.Context, dc *deployContext) error {
	results, err := ReattachChildren(ctx, h.Queries, h.Enqueuer, dc.applicationID)
	if err != nil {
		return err
	}
	if len(results) == 0 {
		return nil
	}
	timeout, clamped := h.budgetWithinTask(ctx, defaultReattachTimeout)
	if h.ReattachTimeout > 0 && h.ReattachTimeout < timeout {
		timeout = h.ReattachTimeout
	} else if clamped {
		dc.log.Logf("%s", clampNotice("wait for network children", timeout))
	}
	poll := h.DependencyPollInterval
	if poll <= 0 {
		poll = defaultDependencyPoll
	}

	var waiting []Reattach
	for _, r := range results {
		switch {
		case r.Err != nil:
			return fmt.Errorf("network child %q: %w", r.Child.Name, r.Err)
		case r.Skipped != "":
			dc.log.Logf("Not reattaching %s: %s", r.Child.Name, r.Skipped)
		default:
			dc.log.Logf("Reattaching %s to %s's new network…", r.Child.Name, dc.appRow.Name)
			waiting = append(waiting, r)
		}
	}

	parent, err := dc.runtime.InspectContainerState(ctx, dc.routable.containerName)
	if err != nil || parent == nil {
		return fmt.Errorf("reading this application's container to reattach its network children: %v", err)
	}

	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	ticker := time.NewTicker(poll)
	defer ticker.Stop()
	// Two polls in a row: a container that is about to crash is "running" once.
	seen := map[pgtype.UUID]int{}
	for len(waiting) > 0 {
		var still []Reattach
		for _, r := range waiting {
			if h.reattached(ctx, dc, r, parent.StartedAt) {
				seen[r.Child.ID]++
			} else {
				seen[r.Child.ID] = 0
			}
			if seen[r.Child.ID] >= 2 {
				dc.log.Logf("%s is running in the new network", r.Child.Name)
				continue
			}
			still = append(still, r)
		}
		waiting = still
		if len(waiting) == 0 {
			break
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("network child %q: %s while waiting for it", waiting[0].Child.Name, taskEnded(ctx))
		case <-deadline.C:
			return fmt.Errorf("network child %q did not come back up within %s; check its logs",
				waiting[0].Child.Name, timeout.Round(time.Second))
		case <-ticker.C:
		}
	}
	return nil
}

// reattached reports whether the child's container started in the parent's current
// namespace and is up: running, never restarted, and passing its check if it has one.
func (h *TaskHandler) reattached(ctx context.Context, dc *deployContext, r Reattach, parentStarted time.Time) bool {
	st, err := dc.runtime.InspectContainerState(ctx, r.Instance.ContainerName)
	if err != nil || st == nil || st.Status != "running" || st.RestartCount > 0 || st.StartedAt.Before(parentStarted) {
		return false
	}
	pt, err := h.Queries.GetProcessType(ctx, r.Instance.ProcessTypeID)
	if err != nil {
		slog.Warn("reattach: could not load the child's process type", "application_id", r.Child.ID.String(), "error", err)
		return false
	}
	switch health := resolveHealthCheck(r.Child, pt); {
	case health.typ == "command":
		return st.Health == "healthy"
	case health.typ == "none" || health.inert:
		return true
	}
	domains, err := h.Queries.ListDomainsByApplication(ctx, r.Child.ID)
	if err != nil {
		return false
	}
	var expect int
	if r.Child.HealthCheckExpectStatus.Valid {
		expect = int(r.Child.HealthCheckExpectStatus.Int32)
	}
	url := fmt.Sprintf("http://%s:%d%s", dc.routable.containerName, resolveContainerPort(r.Child, domains), r.Child.HealthCheckPath.String)
	return probeOnce(ctx, url, expect)
}
