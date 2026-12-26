package service

import (
	"context"
	"fmt"
	"sort"

	"github.com/belune-hq/belune/internal/netshare"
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
