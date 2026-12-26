package handler

import (
	"encoding/json"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/belune-hq/belune/internal/server/middleware"
	"github.com/belune-hq/belune/internal/service"
	"github.com/belune-hq/belune/internal/store/generated"
)

// Host path mounts bind an admin-chosen directory of the HOST into an app's
// containers. Mutations are admin + session only (see routes.go): a leaked admin
// token must not be able to mount the host. The deny list in internal/hostmount is a
// guardrail against mistakes, not the security boundary -- read its package comment.
//
// Nothing here, and nothing anywhere in Belune, creates, checks, modifies or deletes
// the host directory. Docker's refusal of a missing source at deploy time is the
// existence check.

type hostMountResponse struct {
	ID        string `json:"id"`
	HostPath  string `json:"host_path"`
	MountPath string `json:"mount_path"`
	ReadOnly  bool   `json:"read_only"`
	CreatedAt string `json:"created_at"`
}

func toHostMountResponse(m generated.ApplicationHostMount) hostMountResponse {
	return hostMountResponse{
		ID:        uuidToString(m.ID),
		HostPath:  m.HostPath,
		MountPath: m.MountPath,
		ReadOnly:  m.ReadOnly,
		CreatedAt: m.CreatedAt.Time.Format("2006-01-02T15:04:05Z07:00"),
	}
}

//apidoc:tag applications/volumes-backups
//apidoc:title Get Host Mounts
//apidoc:order 20
func (h *Handler) ListApplicationHostMounts(w http.ResponseWriter, r *http.Request) {
	var applicationUUID pgtype.UUID
	if err := applicationUUID.Scan(chi.URLParam(r, "applicationId")); err != nil {
		writeError(w, http.StatusBadRequest, "invalid application id")
		return
	}
	if !h.canAccessApplication(r, applicationUUID) {
		writeError(w, http.StatusForbidden, "access denied")
		return
	}
	rows, err := h.queries.ListApplicationHostMounts(r.Context(), applicationUUID)
	if err != nil {
		writeServerError(w, r, "failed to list host mounts", err)
		return
	}
	out := make([]hostMountResponse, 0, len(rows))
	for _, m := range rows {
		out = append(out, toHostMountResponse(m))
	}
	writeJSON(w, http.StatusOK, out)
}

type createHostMountRequest struct {
	HostPath  string `json:"host_path"`
	MountPath string `json:"mount_path"`
	// ReadOnly defaults to true when omitted: the safe choice must be the lazy one.
	ReadOnly *bool `json:"read_only"`
}

//apidoc:tag applications/volumes-backups
//apidoc:title Create Host Mount
//apidoc:order 21
func (h *Handler) CreateApplicationHostMount(w http.ResponseWriter, r *http.Request) {
	applicationID := chi.URLParam(r, "applicationId")
	var applicationUUID pgtype.UUID
	if err := applicationUUID.Scan(applicationID); err != nil {
		writeError(w, http.StatusBadRequest, "invalid application id")
		return
	}
	if !h.canAccessApplication(r, applicationUUID) {
		writeError(w, http.StatusForbidden, "access denied")
		return
	}

	ctx := r.Context()
	if _, err := h.appService.TargetApplication(ctx, h.queries, applicationUUID, service.ChangeHostMounts); err != nil {
		writeChangeError(w, r, err, "failed to create host mount")
		return
	}

	var req createHostMountRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	var createdBy pgtype.UUID
	_ = createdBy.Scan(middleware.UserIDFromContext(ctx))

	m, err := h.appService.CreateHostMount(ctx, h.queries, applicationUUID, service.HostMountInput{
		HostPath:  req.HostPath,
		MountPath: req.MountPath,
		ReadOnly:  req.ReadOnly,
		BeluneDir: h.cfg.BeluneDir,
		CreatedBy: createdBy,
	})
	if err != nil {
		writeChangeError(w, r, err, "failed to create host mount")
		return
	}

	h.markConfigChanged(ctx, applicationUUID)
	h.audit(r, "application.host_mount.create", "application", applicationID, map[string]any{
		"host_path":  req.HostPath,
		"mount_path": req.MountPath,
		"read_only":  m.ReadOnly,
	})
	writeJSON(w, http.StatusCreated, toHostMountResponse(m))
}

//apidoc:tag applications/volumes-backups
//apidoc:title Delete Host Mount
//apidoc:order 22
func (h *Handler) DeleteApplicationHostMount(w http.ResponseWriter, r *http.Request) {
	applicationID := chi.URLParam(r, "applicationId")
	var applicationUUID, mountUUID pgtype.UUID
	if err := applicationUUID.Scan(applicationID); err != nil {
		writeError(w, http.StatusBadRequest, "invalid application id")
		return
	}
	if err := mountUUID.Scan(chi.URLParam(r, "hostMountId")); err != nil {
		writeError(w, http.StatusBadRequest, "invalid host mount id")
		return
	}
	if !h.canAccessApplication(r, applicationUUID) {
		writeError(w, http.StatusForbidden, "access denied")
		return
	}
	m, err := h.appService.DeleteHostMount(r.Context(), h.queries, applicationUUID, mountUUID)
	if err != nil {
		writeChangeError(w, r, err, "failed to delete host mount")
		return
	}
	h.markConfigChanged(r.Context(), applicationUUID)
	h.audit(r, "application.host_mount.delete", "application", applicationID, map[string]any{
		"host_path":  m.HostPath,
		"mount_path": m.MountPath,
		"read_only":  m.ReadOnly,
	})
	writeJSON(w, http.StatusOK, map[string]string{"status": "deleted"})
}
