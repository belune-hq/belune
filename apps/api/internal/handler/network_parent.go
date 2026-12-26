package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/belune-hq/belune/internal/netshare"
	"github.com/belune-hq/belune/internal/service"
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
	if _, err := h.appService.TargetApplication(ctx, h.queries, id, service.ChangeNetworkParent); err != nil {
		writeChangeError(w, r, err, "failed to update the network parent")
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
	if !bytes.Equal(bytes.TrimSpace(req.ParentApplicationID), []byte("null")) {
		var raw string
		if err := json.Unmarshal(req.ParentApplicationID, &raw); err != nil || parentID.Scan(raw) != nil {
			writeError(w, http.StatusBadRequest, badBody)
			return
		}
	}

	parentName, err := h.appService.SetNetworkParent(ctx, h.queries, id, parentID)
	if err != nil {
		writeChangeError(w, r, err, "failed to update the network parent")
		return
	}
	details := map[string]any{"parent": nil}
	if parentID.Valid {
		details["parent"] = parentName
	}
	h.markConfigChanged(ctx, id)
	h.audit(r, "application.network_parent.update", "application", applicationID, details)
	writeJSON(w, http.StatusOK, networkParentResponse{ParentApplicationID: parentID, Note: networkParentNote})
}

// sharedNetwork is service.SharedNetwork read outside any transaction.
func (h *Handler) sharedNetwork(ctx context.Context, app generated.Application) (*generated.Application, []generated.Application, error) {
	return h.appService.SharedNetwork(ctx, h.queries, app)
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
