package service

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/belune-hq/belune/internal/depwait"
	"github.com/belune-hq/belune/internal/store/generated"
)

const defaultJobTimeoutSeconds = 900

// EffectiveJobTimeout is the job timeout in seconds that the stored value means.
func EffectiveJobTimeout(v pgtype.Int4) int {
	if v.Valid {
		return int(v.Int32)
	}
	return defaultJobTimeoutSeconds
}

// SetRunMode switches an application between a service and a job and returns the
// effective job timeout. Nothing is stopped; the change applies on the next deploy.
// Member-level; see change_errors.go.
//
// ⚠️ It rewrites the dependents' conditions too, so q must be a transaction.
func (s *ApplicationService) SetRunMode(ctx context.Context, q *generated.Queries, appID pgtype.UUID, runMode string, jobTimeoutSeconds *int) (int, error) {
	app, err := s.TargetApplication(ctx, q, appID, ChangeRunMode)
	if err != nil {
		return 0, err
	}
	if runMode != depwait.RunModeService && runMode != depwait.RunModeJob {
		return 0, badRequest(`run_mode must be "service" or "job"`)
	}
	var timeout pgtype.Int4
	if jobTimeoutSeconds != nil {
		t := *jobTimeoutSeconds
		if t < depwait.MinJobTimeoutSeconds || t > depwait.MaxJobTimeoutSeconds {
			return 0, badRequest(fmt.Sprintf("job_timeout_seconds must be between %d and %d, or null for the default",
				depwait.MinJobTimeoutSeconds, depwait.MaxJobTimeoutSeconds))
		}
		timeout = pgtype.Int4{Int32: int32(t), Valid: true}
	}

	if runMode == depwait.RunModeJob && app.RunMode != depwait.RunModeJob {
		reasons, err := s.jobBlockers(ctx, q, app)
		if err != nil {
			return 0, failed("failed to check whether this application can become a job", err)
		}
		if len(reasons) > 0 {
			// Every reason at once: fixing them one 400 at a time is a bad loop.
			return 0, badRequest("cannot become a job: " + strings.Join(reasons, "; "))
		}
	}

	if err := q.SetApplicationRunMode(ctx, generated.SetApplicationRunModeParams{
		ID: appID, RunMode: runMode, JobTimeoutSeconds: timeout,
	}); err != nil {
		return 0, failed("failed to update the run mode", err)
	}
	// Dependents wait for the right thing from now on: ready <-> completed.
	if err := q.RederiveDependencyConditions(ctx, generated.RederiveDependencyConditionsParams{
		DependsOnApplicationID: appID,
		Condition:              depwait.ConditionFor(depwait.KindApplication, runMode),
	}); err != nil {
		return 0, failed("failed to update the run mode", err)
	}
	return EffectiveJobTimeout(timeout), nil
}

// jobBlockers lists everything that stops a service from becoming a job.
func (s *ApplicationService) jobBlockers(ctx context.Context, q *generated.Queries, app generated.Application) ([]string, error) {
	var reasons []string

	domains, err := q.ListDomainsByApplication(ctx, app.ID)
	if err != nil {
		return nil, err
	}
	if len(domains) > 0 {
		reasons = append(reasons, fmt.Sprintf("it has %d domain(s); remove them first", len(domains)))
	}
	ports, err := q.ListApplicationPorts(ctx, app.ID)
	if err != nil {
		return nil, err
	}
	if len(ports) > 0 {
		reasons = append(reasons, fmt.Sprintf("it publishes %d TCP/UDP port(s); remove them first", len(ports)))
	}
	types, err := q.ListProcessTypesByApplication(ctx, app.ID)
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
	tasks, err := q.ListScheduledTasksForApplication(ctx, app.ID)
	if err != nil {
		return nil, err
	}
	if len(tasks) > 0 {
		reasons = append(reasons, fmt.Sprintf("it has %d scheduled task(s), which run inside a running container; delete them first", len(tasks)))
	}
	if app.PreviewBranchPattern.Valid && app.PreviewBranchPattern.String != "" {
		reasons = append(reasons, "previews are enabled; turn them off first")
	}
	parent, children, err := s.SharedNetwork(ctx, q, app)
	if err != nil {
		return nil, err
	}
	if parent != nil || len(children) > 0 {
		reasons = append(reasons, "it shares its network with another application; clear the network parent first")
	}
	return reasons, nil
}
