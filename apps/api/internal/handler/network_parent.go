package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/belune-hq/belune/internal/depwait"
	"github.com/belune-hq/belune/internal/netshare"
	"github.com/belune-hq/belune/internal/runtimesettings"
	"github.com/belune-hq/belune/internal/store/generated"
)

// Network sharing: an application runs inside another application's network
// namespace (Compose's network_mode: service:x). Member-level like dependencies: it
// grants no host power, only a network the project already owns.

type updateNetworkParentRequest struct {
	// ParentApplicationID is a UUID string, or null to leave the shared network.
	ParentApplicationID json.RawMessage `json:"parent_application_id"`
}

type networkParentResponse struct {
	ParentApplicationID pgtype.UUID `json:"parent_application_id"`
	Note                string      `json:"note"`
}

const networkParentNote = "takes effect when this application is next deployed; nothing was changed yet"

// UpdateApplicationNetworkParent sets or clears the application whose network this
// one runs inside.
//
//apidoc:tag applications/resources
//apidoc:title Update Network Parent
//apidoc:order 11
func (h *Handler) UpdateApplicationNetworkParent(w http.ResponseWriter, r *http.Request) {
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
		writeError(w, http.StatusBadRequest, "preview deployments cannot share a network")
		return
	}

	const badBody = `invalid request body: expected {"parent_application_id": "<uuid>"|null}`
	var req updateNetworkParentRequest
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil || req.ParentApplicationID == nil {
		writeError(w, http.StatusBadRequest, badBody)
		return
	}

	var parentID pgtype.UUID
	details := map[string]any{"parent": nil}
	if !bytes.Equal(bytes.TrimSpace(req.ParentApplicationID), []byte("null")) {
		var raw string
		if err := json.Unmarshal(req.ParentApplicationID, &raw); err != nil || parentID.Scan(raw) != nil {
			writeError(w, http.StatusBadRequest, badBody)
			return
		}
		parent, err := h.queries.GetApplication(ctx, parentID)
		// One message for "missing" and "in another project".
		if err != nil || parent.ProjectID != app.ProjectID {
			writeError(w, http.StatusBadRequest, "that application was not found in this project")
			return
		}
		if parent.ID == app.ID {
			writeError(w, http.StatusBadRequest, "an application cannot run inside its own network")
			return
		}
		reasons, err := h.networkParentBlockers(ctx, app, parent)
		if err != nil {
			writeServerError(w, r, "failed to check whether these applications can share a network", err)
			return
		}
		if len(reasons) > 0 {
			writeError(w, http.StatusBadRequest,
				fmt.Sprintf("cannot run inside %s's network: %s", parent.Name, strings.Join(reasons, "; ")))
			return
		}
		details["parent"] = parent.Name
	}

	if err := h.queries.SetApplicationNetworkParent(ctx, generated.SetApplicationNetworkParentParams{
		ID: id, NetworkParentID: parentID,
	}); err != nil {
		writeServerError(w, r, "failed to update the network parent", err)
		return
	}
	h.markConfigChanged(ctx, id)
	h.audit(r, "application.network_parent.update", "application", applicationID, details)
	writeJSON(w, http.StatusOK, networkParentResponse{ParentApplicationID: parentID, Note: networkParentNote})
}

// networkParentBlockers lists, all at once, everything that stops app running inside
// parent's network.
func (h *Handler) networkParentBlockers(ctx context.Context, app, parent generated.Application) ([]string, error) {
	var reasons []string

	// One level only.
	if parent.NetworkParentID.Valid {
		reasons = append(reasons, fmt.Sprintf("%s itself runs inside another application's network", parent.Name))
	}
	children, err := h.queries.ListNetworkChildren(ctx, app.ID)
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
		shape, err := h.shapeBlockers(ctx, a)
		if err != nil {
			return nil, err
		}
		reasons = append(reasons, shape...)
	}

	// What only the child cannot have.
	ports, err := h.queries.ListApplicationPorts(ctx, app.ID)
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

	group, err := netshare.Load(ctx, h.queries, parent.ID)
	if err != nil {
		return nil, err
	}
	member, err := netshare.LoadMember(ctx, h.queries, app)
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
	rows, err := h.queries.ListApplicationDependencies(ctx, app.ID)
	if err != nil {
		return nil, err
	}
	proposed := make([]resolvedDependency, 0, len(rows)+1)
	for _, d := range rows {
		if d.DependsOnApplicationID.Valid {
			proposed = append(proposed, resolvedDependency{kind: depwait.KindApplication, appID: d.DependsOnApplicationID})
		}
	}
	next := app
	next.NetworkParentID = parent.ID
	path, err := h.dependencyCycle(ctx, next, proposed)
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
func (h *Handler) shapeBlockers(ctx context.Context, app generated.Application) ([]string, error) {
	var reasons []string
	if app.ParentApplicationID.Valid {
		reasons = append(reasons, app.Name+" is a preview deployment")
	}
	if app.RunMode == depwait.RunModeJob {
		reasons = append(reasons, app.Name+" is a job")
	}
	types, err := h.queries.ListProcessTypesByApplication(ctx, app.ID)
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

// sharedNetwork reports the application's network parent (asked for or still in use)
// and the applications tied to it as a parent, each sorted by name.
func (h *Handler) sharedNetwork(ctx context.Context, app generated.Application) (parent *generated.Application, children []generated.Application, err error) {
	parentID := app.NetworkParentID
	if !parentID.Valid {
		parentID = app.NetworkJoinedID
	}
	if parentID.Valid {
		p, err := h.queries.GetApplication(ctx, parentID)
		if err != nil {
			return nil, nil, err
		}
		parent = &p
	}
	children, err = h.queries.ListNetworkChildren(ctx, app.ID)
	sort.Slice(children, func(i, j int) bool { return children[i].Name < children[j].Name })
	return parent, children, err
}

// refuseShared writes a 400 and returns true when the application is either end of a
// shared network. what names the thing neither end can have.
func (h *Handler) refuseShared(w http.ResponseWriter, r *http.Request, id pgtype.UUID, what string) bool {
	app, err := h.queries.GetApplication(r.Context(), id)
	if err != nil {
		return false // the caller's own lookup reports it
	}
	parent, children, err := h.sharedNetwork(r.Context(), app)
	if err != nil {
		writeServerError(w, r, "failed to check the shared network", err)
		return true
	}
	if parent == nil && len(children) == 0 {
		return false
	}
	writeError(w, http.StatusBadRequest, netshare.Refusal(what))
	return true
}

// refuseChild writes a 400 and returns true when the application runs inside
// another's network.
func (h *Handler) refuseChild(w http.ResponseWriter, r *http.Request, app generated.Application, what, instead string) bool {
	if !app.NetworkParentID.Valid && !app.NetworkJoinedID.Valid {
		return false
	}
	parent, _, err := h.sharedNetwork(r.Context(), app)
	if err != nil || parent == nil {
		writeServerError(w, r, "failed to check the shared network", err)
		return true
	}
	writeError(w, http.StatusBadRequest, netshare.ChildRefusal(parent.Name, what, fmt.Sprintf(instead, parent.Name)))
	return true
}

// writePortRefusal writes a netshare refusal as a 400, anything else as a 500, and
// reports whether it wrote.
func writePortRefusal(w http.ResponseWriter, r *http.Request, err error) bool {
	if err == nil {
		return false
	}
	var refusal *netshare.RefusalError
	if errors.As(err, &refusal) {
		writeError(w, http.StatusBadRequest, refusal.Error())
		return true
	}
	writeServerError(w, r, "failed to check the shared network", err)
	return true
}
