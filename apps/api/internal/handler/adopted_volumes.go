package handler

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/belune-hq/belune/internal/naming"
	"github.com/belune-hq/belune/internal/service"
	"github.com/belune-hq/belune/internal/store"
	"github.com/belune-hq/belune/internal/store/generated"
)

type adoptVolumeRequest struct {
	Name         string `json:"name"`
	MountPath    string `json:"mount_path"`
	ExternalName string `json:"external_name"`
}

//apidoc:tag applications/volumes-backups
//apidoc:title Adopt Existing Volume
//apidoc:order 3
func (h *Handler) AdoptApplicationVolume(w http.ResponseWriter, r *http.Request) {
	var appID pgtype.UUID
	if err := appID.Scan(chi.URLParam(r, "applicationId")); err != nil {
		writeError(w, http.StatusBadRequest, "invalid application id")
		return
	}
	if !h.canAccessApplication(r, appID) {
		writeError(w, http.StatusForbidden, "access denied")
		return
	}
	var req adoptVolumeRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	name := naming.Slugify(req.Name)
	if name == "" || len(name) > 40 {
		writeError(w, http.StatusBadRequest, "name must contain alphanumeric characters and be at most 40 characters")
		return
	}
	if err := validateMountPath(req.MountPath); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	vol, err := h.appService.AdoptVolume(r.Context(), generated.CreateApplicationVolumeParams{
		ApplicationID: appID, Name: name, MountPath: req.MountPath, ExternalName: pgtype.Text{String: req.ExternalName, Valid: true},
	})
	if err != nil {
		if status, msg, ok := adoptRefusal(err); ok {
			writeError(w, status, msg)
		} else {
			writeServerError(w, r, "failed to adopt volume", err)
		}
		return
	}
	h.markConfigChanged(r.Context(), appID)
	h.audit(r, "adopt_volume", "application_volume", uuidToString(vol.ID), map[string]any{"application_id": uuidToString(appID), "external_name": req.ExternalName, "mount_path": vol.MountPath})
	writeJSON(w, http.StatusCreated, applicationVolumeResponse{ID: uuidToString(vol.ID), Name: vol.Name, MountPath: vol.MountPath, ExternalName: nullableVolumeName(vol.ExternalName), CreatedAt: vol.CreatedAt.Time.Format("2006-01-02T15:04:05Z07:00")})
}

// adoptRefusal maps the ways an adoption is refused.
func adoptRefusal(err error) (int, string, bool) {
	for _, known := range []struct {
		err    error
		status int
	}{
		{store.ErrVolumeClaimsBusy, http.StatusServiceUnavailable},
		{service.ErrExternalVolumeMissing, http.StatusNotFound},
		{service.ErrExternalVolumeClaimed, http.StatusConflict},
		{service.ErrExternalVolumeConflict, http.StatusConflict},
		{service.ErrExternalVolumeConsumer, http.StatusConflict},
		{service.ErrExternalVolumeInUse, http.StatusConflict},
		{service.ErrExternalVolumeManaged, http.StatusBadRequest},
		{service.ErrExternalVolumeLocal, http.StatusBadRequest},
		{service.ErrExternalVolumeName, http.StatusBadRequest},
	} {
		if errors.Is(err, known.err) {
			return known.status, known.err.Error(), true
		}
	}
	return 0, "", false
}
