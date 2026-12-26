package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/belune-hq/belune/internal/service"
)

type networkAliasResponse struct {
	Alias *string `json:"alias"`
	// Supported is false below Docker 28, where no alias can be set or applied.
	Supported bool `json:"supported"`
}

type updateNetworkAliasRequest struct {
	Alias json.RawMessage `json:"alias"`
}

// decodeNetworkAlias reads {"alias": "db" | null}; "" means clear.
func decodeNetworkAlias(r *http.Request) (string, bool) {
	var req updateNetworkAliasRequest
	if err := decodeStrict(r, &req); err != nil || req.Alias == nil {
		return "", false
	}
	if bytes.Equal(bytes.TrimSpace(req.Alias), []byte("null")) {
		return "", true
	}
	var alias string
	if err := json.Unmarshal(req.Alias, &alias); err != nil || alias == "" {
		return "", false
	}
	return alias, true
}

const badNetworkAliasBody = `invalid request body: expected {"alias": "<name>"|null}`

// networkAlias builds the read response. Docker being unreachable reports the
// alias as unsupported rather than failing the page.
func (h *Handler) networkAlias(ctx context.Context, projectID pgtype.UUID, alias string, err error) (networkAliasResponse, error) {
	out := networkAliasResponse{}
	switch {
	case errors.Is(err, pgx.ErrNoRows):
	case err != nil:
		return out, err
	default:
		out.Alias = &alias
	}
	rt, err := service.RuntimeForProject(ctx, h.queries, h.runtimes, projectID)
	if err == nil {
		out.Supported, err = h.aliasPolicy.Supported(ctx, rt)
	}
	if err != nil {
		slog.Warn("could not ask Docker about network aliases", "error", err)
	}
	return out, nil
}

//apidoc:tag applications/resources
//apidoc:title Get Network Alias
func (h *Handler) GetApplicationNetworkAlias(w http.ResponseWriter, r *http.Request) {
	var id pgtype.UUID
	if err := id.Scan(chi.URLParam(r, "applicationId")); err != nil {
		writeError(w, http.StatusBadRequest, "invalid application id")
		return
	}
	if !h.canAccessApplication(r, id) {
		writeError(w, http.StatusForbidden, "access denied")
		return
	}
	app, err := h.queries.GetApplication(r.Context(), id)
	if err != nil {
		writeError(w, http.StatusNotFound, "application not found")
		return
	}
	alias, err := h.queries.GetApplicationNetworkAlias(r.Context(), id)
	out, err := h.networkAlias(r.Context(), app.ProjectID, alias, err)
	if err != nil {
		writeServerError(w, r, "failed to read the network alias", err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

//apidoc:tag applications/resources
//apidoc:title Update Network Alias
func (h *Handler) UpdateApplicationNetworkAlias(w http.ResponseWriter, r *http.Request) {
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
	app, err := h.appService.TargetApplication(ctx, h.queries, id, service.ChangeNetworkAlias)
	if err != nil {
		writeChangeError(w, r, err, "failed to update the network alias")
		return
	}
	alias, ok := decodeNetworkAlias(r)
	if !ok {
		writeError(w, http.StatusBadRequest, badNetworkAliasBody)
		return
	}
	previous, err := h.queries.GetApplicationNetworkAlias(ctx, id)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		writeServerError(w, r, "failed to read the network alias", err)
		return
	}
	if err := h.appService.SetNetworkAlias(ctx, h.queries, id, alias); err != nil {
		writeChangeError(w, r, err, "failed to update the network alias")
		return
	}
	h.audit(r, "application.network_alias.update", "application", applicationID, map[string]any{"alias": alias})

	// Detached: a re-attach cancelled half way would leave a container off its
	// network. Each step has its own deadline.
	if err := h.appService.ApplyNetworkAlias(context.WithoutCancel(ctx), id, previous); err != nil {
		slog.Warn("could not apply the network alias to the running containers", "application_id", applicationID, "error", err)
		h.markConfigChanged(ctx, id)
		writeError(w, http.StatusBadGateway, "the alias was saved but could not be applied to every running container; redeploy the application to apply it")
		return
	}
	stored, err := h.queries.GetApplicationNetworkAlias(ctx, id)
	out, err := h.networkAlias(ctx, app.ProjectID, stored, err)
	if err != nil {
		writeServerError(w, r, "failed to read the network alias", err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

//apidoc:tag databases
//apidoc:title Get Network Alias
func (h *Handler) GetDatabaseNetworkAlias(w http.ResponseWriter, r *http.Request) {
	var id pgtype.UUID
	if err := id.Scan(chi.URLParam(r, "databaseId")); err != nil {
		writeError(w, http.StatusBadRequest, "invalid database id")
		return
	}
	if !h.canAccessDatabase(r, id) {
		writeError(w, http.StatusForbidden, "access denied")
		return
	}
	db, err := h.queries.GetDatabase(r.Context(), id)
	if err != nil {
		writeError(w, http.StatusNotFound, "database not found")
		return
	}
	alias, err := h.queries.GetDatabaseNetworkAlias(r.Context(), id)
	out, err := h.networkAlias(r.Context(), db.ProjectID, alias, err)
	if err != nil {
		writeServerError(w, r, "failed to read the network alias", err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

//apidoc:tag databases
//apidoc:title Update Network Alias
func (h *Handler) UpdateDatabaseNetworkAlias(w http.ResponseWriter, r *http.Request) {
	databaseID := chi.URLParam(r, "databaseId")
	var id pgtype.UUID
	if err := id.Scan(databaseID); err != nil {
		writeError(w, http.StatusBadRequest, "invalid database id")
		return
	}
	if !h.canAccessDatabase(r, id) {
		writeError(w, http.StatusForbidden, "access denied")
		return
	}
	alias, ok := decodeNetworkAlias(r)
	if !ok {
		writeError(w, http.StatusBadRequest, badNetworkAliasBody)
		return
	}
	ctx := r.Context()
	if err := h.dbService.SetNetworkAlias(ctx, h.queries, id, alias); err != nil {
		writeChangeError(w, r, err, "failed to update the network alias")
		return
	}
	h.audit(r, "database.network_alias.update", "database", databaseID, map[string]any{"alias": alias})

	// Detached: a re-attach cancelled half way would leave the database off its
	// network.
	if err := h.dbService.ApplyNetworkAlias(context.WithoutCancel(ctx), id); err != nil {
		slog.Warn("could not apply the network alias to the running database", "database_id", databaseID, "error", err)
		writeError(w, http.StatusBadGateway, "the alias was saved but could not be applied to the running database; it applies when the database is next recreated")
		return
	}

	db, err := h.queries.GetDatabase(ctx, id)
	if err != nil {
		writeError(w, http.StatusNotFound, "database not found")
		return
	}
	stored, err := h.queries.GetDatabaseNetworkAlias(ctx, id)
	out, err := h.networkAlias(ctx, db.ProjectID, stored, err)
	if err != nil {
		writeServerError(w, r, "failed to read the network alias", err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// addressAllowed refuses to store an address whose bare host is a live network
// alias. old are the addresses it replaces. It writes the response on refusal.
func (h *Handler) addressAllowed(w http.ResponseWriter, r *http.Request, old []string, updated ...string) bool {
	if err := h.aliasPolicy.CheckAddress(r.Context(), h.runtimes, old, updated); err != nil {
		writeChangeError(w, r, err, "failed to check the network aliases")
		return false
	}
	return true
}
