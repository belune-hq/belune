package worker

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/belune-hq/belune/internal/depwait"
	"github.com/belune-hq/belune/internal/status"
	"github.com/belune-hq/belune/internal/store/generated"
)

const (
	// defaultDependencyTimeout is applications.dependency_timeout_seconds when NULL.
	defaultDependencyTimeout = 300 * time.Second
	// defaultDependencyPoll is how often the wait re-reads its dependencies.
	defaultDependencyPoll = 3 * time.Second
)

// waitDependencies is the deploy.wait_dependencies stage: it blocks until every
// dependency of the application is ready, one has failed, or the timeout passes.
//
// It sits AFTER prepare_image and ensure_networks and BEFORE the first container is
// touched, so (1) the build overlaps the dependency coming up and (2) ⛔ a failed or
// timed-out wait leaves the current containers untouched and serving: nothing of this
// deploy exists yet, so there is nothing to compensate and nothing to remove.
//
// It never triggers anything. A dependency that is not running is reported, not
// started.
//
// Concurrency bound: the worker pool is 8 goroutines (worker.go, Concurrency: 8) and a
// waiting deploy holds one for up to the timeout. A deadlock would need every goroutine
// waiting on a deploy that is still queued behind them; topological enqueue (templates
// today, the importer in 0.4.0) puts a dependency's task ahead of its dependents', and
// the timeout bounds whatever remains. There is deliberately no scheduler here. No
// database connection is held across the sleep: every poll is its own short queries.
func (h *TaskHandler) waitDependencies(ctx context.Context, dc *deployContext) error {
	edges, err := h.Queries.ListApplicationDependencies(ctx, dc.applicationID)
	if err != nil {
		return fmt.Errorf("reading dependencies: %w", err)
	}
	if edges, err = h.withNetworkParent(ctx, dc, edges); err != nil {
		return err
	}
	if len(edges) == 0 {
		return nil
	}

	timeout := defaultDependencyTimeout
	if dc.app.DependencyTimeoutSeconds.Valid {
		timeout = time.Duration(dc.app.DependencyTimeoutSeconds.Int32) * time.Second
	}
	poll := h.DependencyPollInterval
	if poll <= 0 {
		poll = defaultDependencyPoll
	}
	budget, clamped := h.budgetWithinTask(ctx, timeout)
	if clamped {
		dc.log.Logf("%s", clampNotice("wait", budget))
		timeout = budget
	}
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	ticker := time.NewTicker(poll)
	defer ticker.Stop()

	dc.log.Logf("Waiting for %d %s before starting", len(edges), plural(len(edges), "dependency", "dependencies"))

	// lastReason is what was last LOGGED per edge, so a reason is logged once when it
	// changes and not once per poll.
	lastReason := map[pgtype.UUID]string{}
	for {
		allReady := true
		var blocking string
		var blockingReason string
		for _, e := range edges {
			res, err := h.evaluateDependency(ctx, dc, e)
			if err != nil {
				// A Docker or database hiccup is not the dependency's fault: keep
				// waiting and let the timeout decide.
				slog.Warn("could not read a dependency's state", "dependency", e.TargetName, "error", err)
				res = depwait.Result{Verdict: depwait.Waiting, Reason: "state could not be read"}
			}
			if key := res.Verdict.String() + ": " + res.Reason; lastReason[e.ID] != key {
				switch res.Verdict {
				case depwait.Ready:
					dc.log.Logf("%s is ready", e.TargetName)
				case depwait.Waiting:
					dc.log.Logf("Waiting for %s (%s)", e.TargetName, res.Reason)
				case depwait.Failed:
					dc.log.Logf("%s cannot be waited for: %s", e.TargetName, res.Reason)
				}
				lastReason[e.ID] = key
			}
			switch res.Verdict {
			case depwait.Failed:
				return fmt.Errorf("dependency %q: %s", e.TargetName, res.Reason)
			case depwait.Waiting:
				allReady = false
				if blocking == "" {
					blocking, blockingReason = e.TargetName, res.Reason
				}
			}
		}
		if allReady {
			dc.log.Logf("All dependencies are ready")
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("dependency %q: %s while waiting", blocking, taskEnded(ctx))
		case <-deadline.C:
			return fmt.Errorf("dependency %q: not ready after %s: %s", blocking, timeout.Round(time.Second), blockingReason)
		case <-ticker.C:
		}
	}
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

// evaluateDependency gathers the facts for one edge and hands them to depwait.Decide.
func (h *TaskHandler) evaluateDependency(ctx context.Context, dc *deployContext, e generated.ListApplicationDependenciesRow) (depwait.Result, error) {
	if e.DependsOnDatabaseID.Valid {
		db, err := h.Queries.GetDatabase(ctx, e.DependsOnDatabaseID)
		if err != nil {
			return depwait.Result{}, fmt.Errorf("reading the database: %w", err)
		}
		in := depwait.Input{Kind: depwait.KindDatabase, Condition: depwait.ConditionReady, DBStatus: db.Status}
		if depwait.NeedsProbe(db.Status) && db.InternalHost.Valid && db.InternalPort.Valid {
			addr := net.JoinHostPort(db.InternalHost.String, strconv.Itoa(int(db.InternalPort.Int32)))
			in.ProbeOK = h.probeTCP(ctx, addr)
		}
		return depwait.Decide(in), nil
	}

	target, err := h.Queries.GetApplication(ctx, e.DependsOnApplicationID)
	if err != nil {
		return depwait.Result{}, fmt.Errorf("reading the application: %w", err)
	}
	// A stored edge's condition follows its target as it is now. Only the implicit
	// network-parent edge carries one of its own.
	condition := depwait.ConditionFor(depwait.KindApplication, target.RunMode)
	if e.Condition == depwait.ConditionStarted {
		condition = depwait.ConditionStarted
	}
	in := depwait.Input{
		Kind:      depwait.KindApplication,
		Condition: condition,
		RunMode:   target.RunMode,
		AppStatus: target.Status,
	}
	inflight, err := h.Queries.ListApplicationDeploymentStates(ctx, target.ID)
	if err != nil {
		return depwait.Result{}, fmt.Errorf("listing deployments: %w", err)
	}
	in.InFlight = len(inflight) > 0
	if latest, err := h.Queries.GetLatestFinishedDeployment(ctx, target.ID); err == nil {
		in.LatestFinished = latest.Status
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return depwait.Result{}, fmt.Errorf("reading the latest deployment: %w", err)
	}
	// The network parent is joined, not asked: what matters is that its container is
	// up now. Without this a parent whose deploy failed only because a child did not
	// come back would refuse that child's next deploy, and neither could recover.
	if e.DependsOnApplicationID == dc.app.NetworkParentID && in.LatestFinished == depwait.DeployFailed &&
		(target.Status == status.ApplicationRunning || target.Status == status.ApplicationUnhealthy) {
		in.LatestFinished = depwait.DeploySuccess
	}
	if in.Condition == depwait.ConditionCompleted || in.InFlight || in.LatestFinished != depwait.DeploySuccess {
		// Container facts only matter once the decision reaches them.
		return depwait.Decide(in), nil
	}

	types, err := h.Queries.ListProcessTypesByApplication(ctx, target.ID)
	if err != nil {
		return depwait.Result{}, fmt.Errorf("listing process types: %w", err)
	}
	for _, t := range types {
		if t.Routable {
			in.Replicas = int(t.Replicas)
			break
		}
	}
	rows, err := h.Queries.ListRoutableInstancesByApplication(ctx, target.ID)
	if err != nil {
		return depwait.Result{}, fmt.Errorf("listing instances: %w", err)
	}
	rt, err := h.Runtimes.For(ctx, dc.appRow.ServerID)
	if err != nil {
		return depwait.Result{}, fmt.Errorf("resolving the runtime: %w", err)
	}
	for _, row := range rows {
		st, err := rt.InspectContainerState(ctx, row.ContainerName)
		if err != nil {
			return depwait.Result{}, fmt.Errorf("inspecting %s: %w", row.ContainerName, err)
		}
		if st == nil {
			continue
		}
		in.Containers = append(in.Containers, depwait.ContainerFact{Running: st.Status == "running", Health: st.Health})
	}
	return depwait.Decide(in), nil
}

// probeTCP reports whether a TCP connection to addr succeeds. For a database this is
// the readiness test, and it works because the official images' init phases listen on
// a Unix socket or localhost only and open the TCP port once init is done. The API
// container joins the project network in ensureNetworks, which runs before this stage.
func (h *TaskHandler) probeTCP(ctx context.Context, addr string) bool {
	if h.ProbeTCP != nil {
		return h.ProbeTCP(ctx, addr)
	}
	return depwait.DialTCP(ctx, addr)
}

// withNetworkParent adds the application's network parent as an implicit "started"
// dependency: Docker refuses to create a container in a stopped one's network, and
// running is all it asks. Not a stored row. A stored edge to the parent replaces it, so
// someone who asked to wait for healthy still does.
func (h *TaskHandler) withNetworkParent(ctx context.Context, dc *deployContext, edges []generated.ListApplicationDependenciesRow) ([]generated.ListApplicationDependenciesRow, error) {
	parentID := dc.app.NetworkParentID
	if !parentID.Valid {
		return edges, nil
	}
	for _, e := range edges {
		if e.DependsOnApplicationID == parentID {
			return edges, nil
		}
	}
	parent, err := h.Queries.GetApplication(ctx, parentID)
	if err != nil {
		return nil, fmt.Errorf("reading the network parent: %w", err)
	}
	return append(edges, generated.ListApplicationDependenciesRow{
		ID: parentID, ApplicationID: dc.applicationID, DependsOnApplicationID: parentID,
		Condition: depwait.ConditionStarted, TargetName: parent.Name,
	}), nil
}
