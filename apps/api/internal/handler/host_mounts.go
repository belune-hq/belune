package handler

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/belune-hq/belune/internal/hostmount"
	"github.com/belune-hq/belune/internal/server/middleware"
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

	// ⛔ A preview runs untrusted PR code and is redeployed on every push, so it must
	// never carry a host path. Previews don't inherit the parent's mounts, but this
	// route takes any application id: refuse a preview here, not just at deploy.
	app, err := h.queries.GetApplication(r.Context(), applicationUUID)
	if err != nil {
		writeError(w, http.StatusNotFound, "application not found")
		return
	}
	if app.ParentApplicationID.Valid {
		writeError(w, http.StatusBadRequest, "preview deployments cannot mount host paths; add the mount to the parent application")
		return
	}

	var req createHostMountRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if err := hostmount.Validate(req.HostPath, h.cfg.BeluneDir); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := validateMountPath(req.MountPath); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	readOnly := true
	if req.ReadOnly != nil {
		readOnly = *req.ReadOnly
	}

	ctx := r.Context()
	// A container path may be used once across volumes, file mounts and host mounts;
	// Docker would otherwise fail the deploy with "Duplicate mount point".
	clash, err := h.mountPathInUse(r, applicationUUID, req.MountPath)
	if err != nil {
		writeServerError(w, r, "failed to check mount paths", err)
		return
	}
	if clash {
		writeError(w, http.StatusConflict, "this container path is already used by a volume, file mount or host path mount on this application")
		return
	}

	// A read-write host path is shared by every container, so it cannot coexist with
	// more than one replica (mirrors validateScale's rule for volumes).
	if !readOnly {
		types, err := h.queries.ListProcessTypesByApplication(ctx, applicationUUID)
		if err != nil {
			writeServerError(w, r, "failed to check replicas", err)
			return
		}
		for _, pt := range types {
			if pt.Replicas > 1 {
				writeError(w, http.StatusConflict, "this application runs more than one replica, and a read-write host path would be written by every container at once; scale to 1 or mount it read-only")
				return
			}
		}
	}

	var createdBy pgtype.UUID
	_ = createdBy.Scan(middleware.UserIDFromContext(ctx))

	m, err := h.queries.CreateApplicationHostMount(ctx, generated.CreateApplicationHostMountParams{
		ApplicationID: applicationUUID,
		HostPath:      req.HostPath,
		MountPath:     req.MountPath,
		ReadOnly:      readOnly,
		CreatedBy:     createdBy,
	})
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			writeError(w, http.StatusConflict, "this container path is already used by a volume, file mount or host path mount on this application")
			return
		}
		writeServerError(w, r, "failed to create host mount", err)
		return
	}

	h.markConfigChanged(ctx, applicationUUID)
	h.audit(r, "application.host_mount.create", "application", applicationID, map[string]any{
		"host_path":  req.HostPath,
		"mount_path": req.MountPath,
		"read_only":  readOnly,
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
	m, err := h.queries.GetApplicationHostMount(r.Context(), mountUUID)
	// The mount must belong to the application in the path.
	if err != nil || m.ApplicationID != applicationUUID {
		writeError(w, http.StatusNotFound, "host mount not found")
		return
	}
	// Row only: the host directory is never touched.
	if err := h.queries.DeleteApplicationHostMount(r.Context(), mountUUID); err != nil {
		writeServerError(w, r, "failed to delete host mount", err)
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

// mountPathInUse reports whether the container path is taken by any of the
// application's volumes, file mounts or host mounts.
func (h *Handler) mountPathInUse(r *http.Request, appID pgtype.UUID, mountPath string) (bool, error) {
	ctx := r.Context()
	vols, err := h.queries.ListApplicationVolumes(ctx, appID)
	if err != nil {
		return false, err
	}
	for _, v := range vols {
		if v.MountPath == mountPath {
			return true, nil
		}
	}
	fms, err := h.queries.ListApplicationFileMounts(ctx, appID)
	if err != nil {
		return false, err
	}
	for _, f := range fms {
		if f.MountPath == mountPath {
			return true, nil
		}
	}
	hms, err := h.queries.ListApplicationHostMounts(ctx, appID)
	if err != nil {
		return false, err
	}
	for _, m := range hms {
		if m.MountPath == mountPath {
			return true, nil
		}
	}
	return false, nil
}
