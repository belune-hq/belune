package service

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/belune-hq/belune/internal/depwait"
	"github.com/belune-hq/belune/internal/netshare"
	"github.com/belune-hq/belune/internal/runtimesettings"
	"github.com/belune-hq/belune/internal/store/generated"
)

// SharedNetwork reports the application's network parent (asked for or still in use)
// and the applications tied to it as a parent, each sorted by name.
func (s *ApplicationService) SharedNetwork(ctx context.Context, q *generated.Queries, app generated.Application) (parent *generated.Application, children []generated.Application, err error) {
	parentID := app.NetworkParentID
	if !parentID.Valid {
		parentID = app.NetworkJoinedID
	}
	if parentID.Valid {
		p, err := q.GetApplication(ctx, parentID)
		if err != nil {
			return nil, nil, err
		}
		parent = &p
	}
	children, err = q.ListNetworkChildren(ctx, app.ID)
	sort.Slice(children, func(i, j int) bool { return children[i].Name < children[j].Name })
	return parent, children, err
}

// childRefusal refuses something only the parent can have when the application runs
// inside another's network. instead has one %s for the parent's name.
func (s *ApplicationService) childRefusal(ctx context.Context, q *generated.Queries, app generated.Application, what, instead string) error {
	if !app.NetworkParentID.Valid && !app.NetworkJoinedID.Valid {
		return nil
	}
	parent, _, err := s.SharedNetwork(ctx, q, app)
	if err != nil || parent == nil {
		return failed("failed to check the shared network", err)
	}
	return badRequest(netshare.ChildRefusal(parent.Name, what, fmt.Sprintf(instead, parent.Name)))
}

// SetNetworkParent sets the application whose network this one runs inside, or
// clears it when parentID is not valid. It returns the parent's name, "" when
// cleared. Member-level; see change_errors.go.
func (s *ApplicationService) SetNetworkParent(ctx context.Context, q *generated.Queries, appID, parentID pgtype.UUID) (string, error) {
	app, err := s.TargetApplication(ctx, q, appID, ChangeNetworkParent)
	if err != nil {
		return "", err
	}
	var parentName string
	if parentID.Valid {
		parent, err := q.GetApplication(ctx, parentID)
		// One message for "missing" and "in another project".
		if err != nil || parent.ProjectID != app.ProjectID {
			return "", badRequest("that application was not found in this project")
		}
		if parent.ID == app.ID {
			return "", badRequest("an application cannot run inside its own network")
		}
		reasons, err := s.networkParentBlockers(ctx, q, app, parent)
		if err != nil {
			return "", failed("failed to check whether these applications can share a network", err)
		}
		if len(reasons) > 0 {
			return "", badRequest(fmt.Sprintf("cannot run inside %s's network: %s", parent.Name, strings.Join(reasons, "; ")))
		}
		parentName = parent.Name
	}
	if err := q.SetApplicationNetworkParent(ctx, generated.SetApplicationNetworkParentParams{
		ID: appID, NetworkParentID: parentID,
	}); err != nil {
		return "", failed("failed to update the network parent", err)
	}
	return parentName, nil
}

// networkParentBlockers lists, all at once, everything that stops app running inside
// parent's network.
func (s *ApplicationService) networkParentBlockers(ctx context.Context, q *generated.Queries, app, parent generated.Application) ([]string, error) {
	var reasons []string

	if alias, err := q.GetApplicationNetworkAlias(ctx, app.ID); err == nil {
		reasons = append(reasons, fmt.Sprintf("it has the network alias `%s`, which an application with no address of its own cannot have; remove it first", alias))
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return nil, err
	}
	// One level only.
	if parent.NetworkParentID.Valid {
		reasons = append(reasons, fmt.Sprintf("%s itself runs inside another application's network", parent.Name))
	}
	children, err := q.ListNetworkChildren(ctx, app.ID)
	if err != nil {
		return nil, err
	}
	if len(children) > 0 {
		names := make([]string, len(children))
		for i, c := range children {
			names[i] = c.Name
		}
		reasons = append(reasons, fmt.Sprintf("%s already run(s) inside %s's network, and an application cannot be both",
			strings.Join(names, ", "), app.Name))
	}

	for _, a := range []generated.Application{app, parent} {
		shape, err := shapeBlockers(ctx, q, a)
		if err != nil {
			return nil, err
		}
		reasons = append(reasons, shape...)
	}

	// What only the child cannot have.
	ports, err := q.ListApplicationPorts(ctx, app.ID)
	if err != nil {
		return nil, err
	}
	if len(ports) > 0 {
		reasons = append(reasons, fmt.Sprintf("%s publishes %d TCP/UDP port(s); remove them and add them on %s instead",
			app.Name, len(ports), parent.Name))
	}
	settings, err := runtimesettings.Parse(app.RuntimeSettings)
	if err != nil {
		return nil, err
	}
	if len(settings.ExtraHosts) > 0 {
		reasons = append(reasons, fmt.Sprintf("%s has extra hosts in its runtime settings, which Docker refuses on a shared network; remove them", app.Name))
	}

	group, err := netshare.Load(ctx, q, parent.ID)
	if err != nil {
		return nil, err
	}
	member, err := netshare.LoadMember(ctx, q, app)
	if err != nil {
		return nil, err
	}
	// Re-saving the same parent must not count the child against itself.
	without := netshare.Group{Parent: group.Parent}
	for _, c := range group.Children {
		if c.App.ID != app.ID {
			without.Children = append(without.Children, c)
		}
	}
	with := netshare.Group{Parent: without.Parent, Children: append(append([]netshare.Member{}, without.Children...), member)}
	reasons = append(reasons, netshare.Added(without.Collisions(), with.Collisions())...)

	// The parent is an implicit dependency, so it must not close a loop.
	rows, err := q.ListApplicationDependencies(ctx, app.ID)
	if err != nil {
		return nil, err
	}
	proposed := make([]ResolvedDependency, 0, len(rows)+1)
	for _, d := range rows {
		if d.DependsOnApplicationID.Valid {
			proposed = append(proposed, ResolvedDependency{Kind: depwait.KindApplication, appID: d.DependsOnApplicationID})
		}
	}
	next := app
	next.NetworkParentID = parent.ID
	path, err := dependencyCycle(ctx, q, next, proposed)
	if err != nil {
		return nil, err
	}
	if path != "" {
		reasons = append(reasons, "it would make a dependency cycle: "+path)
	}
	return reasons, nil
}

// shapeBlockers is what neither end of a shared network may be: they share one port
// space, so each is exactly one long-running container.
func shapeBlockers(ctx context.Context, q *generated.Queries, app generated.Application) ([]string, error) {
	var reasons []string
	if app.ParentApplicationID.Valid {
		reasons = append(reasons, app.Name+" is a preview deployment")
	}
	if app.RunMode == depwait.RunModeJob {
		reasons = append(reasons, app.Name+" is a job")
	}
	types, err := q.ListProcessTypesByApplication(ctx, app.ID)
	if err != nil {
		return nil, err
	}
	for _, t := range types {
		switch {
		case !t.Routable:
			reasons = append(reasons, fmt.Sprintf("%s has an extra process type %q; delete it first", app.Name, t.Name))
		case t.Replicas != 1:
			reasons = append(reasons, fmt.Sprintf("%s runs %d replicas of %q; set it to 1 first", app.Name, t.Replicas, t.Name))
		}
	}
	if app.PreviewBranchPattern.Valid && app.PreviewBranchPattern.String != "" {
		reasons = append(reasons, app.Name+" has previews enabled; turn them off first")
	}
	return reasons, nil
}
