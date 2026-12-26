package service

import (
	"context"
	"fmt"
	"sort"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/belune-hq/belune/internal/depwait"
	"github.com/belune-hq/belune/internal/store/generated"
)

const (
	maxDependencies          = depwait.MaxDependencies
	defaultDependencyTimeout = 300
	minDependencyTimeout     = 10
	maxDependencyTimeout     = 1800
)

// EffectiveDependencyTimeout is the wait in seconds that the stored value means.
func EffectiveDependencyTimeout(v pgtype.Int4) int {
	if v.Valid {
		return int(v.Int32)
	}
	return defaultDependencyTimeout
}

// DependencyTarget is one thing to wait for, as asked. The condition of the edge is
// derived from the target, never given.
type DependencyTarget struct {
	Kind     string
	TargetID string
}

// DependenciesInput is an application's whole dependency list and wait timeout.
type DependenciesInput struct {
	Targets []DependencyTarget
	// TimeoutSeconds is nil for the default.
	TimeoutSeconds *int
	CreatedBy      pgtype.UUID
}

// ResolvedDependency is a validated target with the condition the server derived.
type ResolvedDependency struct {
	Kind      string
	Name      string
	Condition string

	appID pgtype.UUID
	dbID  pgtype.UUID
}

// DependenciesResult is what was saved.
type DependenciesResult struct {
	Dependencies   []ResolvedDependency
	TimeoutSeconds int
}

// SetDependencies REPLACES the application's dependency list and wait timeout.
// Member-level; see change_errors.go.
//
// ⚠️ It deletes before it inserts, so q must be a transaction.
func (s *ApplicationService) SetDependencies(ctx context.Context, q *generated.Queries, appID pgtype.UUID, in DependenciesInput) (DependenciesResult, error) {
	var none DependenciesResult
	app, err := s.TargetApplication(ctx, q, appID, ChangeDependencies)
	if err != nil {
		return none, err
	}
	if len(in.Targets) > maxDependencies {
		return none, badRequest(fmt.Sprintf("at most %d dependencies", maxDependencies))
	}
	var timeout pgtype.Int4
	if in.TimeoutSeconds != nil {
		t := *in.TimeoutSeconds
		if t < minDependencyTimeout || t > maxDependencyTimeout {
			return none, badRequest(fmt.Sprintf("timeout_seconds must be between %d and %d, or null for the default", minDependencyTimeout, maxDependencyTimeout))
		}
		timeout = pgtype.Int4{Int32: int32(t), Valid: true}
	}

	resolved := make([]ResolvedDependency, 0, len(in.Targets))
	seen := map[string]bool{}
	for _, d := range in.Targets {
		var target pgtype.UUID
		if err := target.Scan(d.TargetID); err != nil {
			return none, badRequest(fmt.Sprintf("invalid target_id %q", d.TargetID))
		}
		key := d.Kind + ":" + uuidToString(target)
		if seen[key] {
			return none, badRequest("duplicate dependency: " + d.TargetID)
		}
		seen[key] = true

		// One message for "missing" and "in another project": it must not reveal
		// whether a target exists elsewhere.
		notFound := fmt.Sprintf("%s %s was not found in this project", d.Kind, d.TargetID)
		switch d.Kind {
		case depwait.KindApplication:
			t, err := q.GetApplication(ctx, target)
			if err != nil || t.ProjectID != app.ProjectID {
				return none, badRequest(notFound)
			}
			if t.ID == app.ID {
				return none, badRequest("an application cannot depend on itself")
			}
			if t.ParentApplicationID.Valid {
				return none, badRequest(fmt.Sprintf("%q is a preview deployment and cannot be a dependency", t.Name))
			}
			resolved = append(resolved, ResolvedDependency{
				Kind: d.Kind, appID: t.ID, Name: t.Name,
				Condition: depwait.ConditionFor(d.Kind, t.RunMode),
			})
		case depwait.KindDatabase:
			t, err := q.GetDatabase(ctx, target)
			if err != nil || t.ProjectID != app.ProjectID {
				return none, badRequest(notFound)
			}
			resolved = append(resolved, ResolvedDependency{
				Kind: d.Kind, dbID: t.ID, Name: t.Name, Condition: depwait.ConditionReady,
			})
		default:
			return none, badRequest(fmt.Sprintf("kind must be %q or %q", depwait.KindApplication, depwait.KindDatabase))
		}
	}

	if path, err := dependencyCycle(ctx, q, app, resolved); err != nil {
		return none, failed("failed to check dependencies for a cycle", err)
	} else if path != "" {
		return none, badRequest("dependency cycle: " + path)
	}

	save := func() error {
		if err := q.DeleteApplicationDependencies(ctx, app.ID); err != nil {
			return fmt.Errorf("clearing dependencies: %w", err)
		}
		for _, d := range resolved {
			if _, err := q.InsertApplicationDependency(ctx, generated.InsertApplicationDependencyParams{
				ApplicationID:          app.ID,
				DependsOnApplicationID: d.appID,
				DependsOnDatabaseID:    d.dbID,
				Condition:              d.Condition,
				CreatedBy:              in.CreatedBy,
			}); err != nil {
				return fmt.Errorf("adding dependency on %s: %w", d.Name, err)
			}
		}
		return q.SetApplicationDependencyTimeout(ctx, generated.SetApplicationDependencyTimeoutParams{
			ID: app.ID, DependencyTimeoutSeconds: timeout,
		})
	}
	if err := save(); err != nil {
		return none, failed("failed to save dependencies", err)
	}
	return DependenciesResult{Dependencies: resolved, TimeoutSeconds: EffectiveDependencyTimeout(timeout)}, nil
}

// dependencyCycle returns the cycle ("api → worker → api") the proposed list would
// create over application→application edges, or "" when there is none. It reads the
// project's EXISTING edges, so a cycle that closes through rows this request does not
// touch is found; this application's own existing edges are dropped first, because the
// request replaces them. Databases are sinks and cannot be part of a cycle.
func dependencyCycle(ctx context.Context, q *generated.Queries, app generated.Application, proposed []ResolvedDependency) (string, error) {
	edgeRows, err := q.ListProjectApplicationEdges(ctx, app.ProjectID)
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
		if d.Kind != depwait.KindApplication {
			continue
		}
		to := uuidToString(d.appID)
		edges[appKey] = append(edges[appKey], to)
		nodes[appKey], nodes[to] = true, true
	}
	// A network child waits for its parent without a stored row. app carries this
	// application's own (possibly proposed) parent; the others are read.
	network, err := q.ListProjectNetworkEdges(ctx, app.ProjectID)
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
		a, err := q.GetApplication(ctx, u)
		if err != nil {
			names = append(names, id)
			continue
		}
		names = append(names, a.Name)
	}
	return depwait.FormatCycle(names), nil
}
