package handler

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/belune-hq/belune/internal/appvalidate"
	"github.com/belune-hq/belune/internal/store/generated"
)

// fileMountReservedPrefixes reject a mount under a kernel/pseudo filesystem.
// validateFilePath and validateFileMode are appvalidate's: the rules live there so
// the Compose importer asks the same question.
func validateFilePath(p string) error { return appvalidate.FilePath(p) }

func validateFileMode(mode string) (string, error) { return appvalidate.FileMode(mode) }

type fileMountResponse struct {
	ID        string `json:"id"`
	MountPath string `json:"mount_path"`
	Content   string `json:"content,omitempty"`
	IsSecret  bool   `json:"is_secret"`
	FileMode  string `json:"file_mode"`
	// Set true when the mount holds secret content that is masked in this
	// response — the client shows "set" without the value.
	ContentMasked bool   `json:"content_masked"`
	CreatedAt     string `json:"created_at"`
}

// toFileMountResponse decrypts + masks a row for the API. Secret content is
// never returned; non-secret content is decrypted so it can be viewed/edited.
func (h *Handler) toFileMountResponse(fm generated.ApplicationFileMount) fileMountResponse {
	resp := fileMountResponse{
		ID:        uuidToString(fm.ID),
		MountPath: fm.MountPath,
		IsSecret:  fm.IsSecret,
		FileMode:  fm.FileMode,
		CreatedAt: fm.CreatedAt.Time.Format("2006-01-02T15:04:05Z07:00"),
	}
	if fm.IsSecret {
		resp.ContentMasked = true
		return resp
	}
	if decrypted, err := h.cfg.Keyring.Decrypt(fm.ContentEncrypted); err == nil {
		resp.Content = string(decrypted)
	}
	return resp
}

// RevealFileMount returns the decrypted content of a single file mount. It
// exists so a secret mount (whose content is masked in list/get) can be loaded
// into the editor for in-place editing instead of forcing a full rewrite. The
// reveal is audited because it deliberately hands back plaintext the UI
// otherwise hides.
//
//apidoc:tag applications/file-mounts
func (h *Handler) RevealFileMount(w http.ResponseWriter, r *http.Request) {
	applicationID := chi.URLParam(r, "applicationId")
	var applicationUUID pgtype.UUID
	if err := applicationUUID.Scan(applicationID); err != nil {
		writeError(w, http.StatusBadRequest, "invalid application id")
		return
	}

	fileMountID := chi.URLParam(r, "fileMountId")
	var fileMountUUID pgtype.UUID
	if err := fileMountUUID.Scan(fileMountID); err != nil {
		writeError(w, http.StatusBadRequest, "invalid file mount id")
		return
	}

	if !h.canAccessApplication(r, applicationUUID) {
		writeError(w, http.StatusForbidden, "access denied")
		return
	}

	fm, err := h.queries.GetApplicationFileMount(r.Context(), fileMountUUID)
	if err != nil {
		writeError(w, http.StatusNotFound, "file mount not found")
		return
	}
	if fm.ApplicationID != applicationUUID {
		writeError(w, http.StatusNotFound, "file mount not found")
		return
	}

	content, err := h.cfg.Keyring.Decrypt(fm.ContentEncrypted)
	if err != nil {
		writeServerError(w, r, "failed to decrypt content", err)
		return
	}

	h.audit(r, "reveal_file_mount", "application_file_mount", fileMountID, map[string]any{
		"application_id": applicationID,
		"mount_path":     fm.MountPath,
	})

	writeJSON(w, http.StatusOK, map[string]string{"content": string(content)})
}

//apidoc:tag applications/file-mounts
//apidoc:title Get Mounts
//apidoc:order 1
func (h *Handler) ListFileMounts(w http.ResponseWriter, r *http.Request) {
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

	mounts, err := h.queries.ListApplicationFileMounts(r.Context(), applicationUUID)
	if err != nil {
		writeServerError(w, r, "failed to list file mounts", err)
		return
	}

	out := make([]fileMountResponse, 0, len(mounts))
	for _, fm := range mounts {
		out = append(out, h.toFileMountResponse(fm))
	}
	writeJSON(w, http.StatusOK, out)
}

type createFileMountRequest struct {
	MountPath string `json:"mount_path"`
	Content   string `json:"content"`
	IsSecret  bool   `json:"is_secret"`
	FileMode  string `json:"file_mode"`
}

//apidoc:tag applications/file-mounts
//apidoc:title Create Mount
//apidoc:order 2
func (h *Handler) CreateFileMount(w http.ResponseWriter, r *http.Request) {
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

	var req createFileMountRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}

	if err := validateFilePath(req.MountPath); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	mode, err := validateFileMode(req.FileMode)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	encrypted, err := h.cfg.Keyring.Encrypt([]byte(req.Content))
	if err != nil {
		writeServerError(w, r, "failed to encrypt content", err)
		return
	}

	fm, err := h.queries.CreateApplicationFileMount(r.Context(), generated.CreateApplicationFileMountParams{
		ApplicationID:    applicationUUID,
		MountPath:        req.MountPath,
		ContentEncrypted: encrypted,
		IsSecret:         req.IsSecret,
		FileMode:         mode,
	})
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			writeError(w, http.StatusConflict, "a file mount already exists at this path")
			return
		}
		writeServerError(w, r, "failed to create file mount", err)
		return
	}

	h.markConfigChanged(r.Context(), applicationUUID)

	h.audit(r, "create_file_mount", "application_file_mount", uuidToString(fm.ID), map[string]any{
		"application_id": applicationID,
		"mount_path":     req.MountPath,
		"is_secret":      req.IsSecret,
	})
	writeJSON(w, http.StatusCreated, h.toFileMountResponse(fm))
}

type updateFileMountRequest struct {
	// Content is optional on update: when nil, the stored content is kept (so a
	// secret can be edited without re-sending it). When non-nil (including ""),
	// it replaces the stored content.
	Content  *string `json:"content"`
	IsSecret bool    `json:"is_secret"`
	FileMode string  `json:"file_mode"`
}

//apidoc:tag applications/file-mounts
//apidoc:title Update Mount
//apidoc:order 3
func (h *Handler) UpdateFileMount(w http.ResponseWriter, r *http.Request) {
	applicationID := chi.URLParam(r, "applicationId")
	var applicationUUID pgtype.UUID
	if err := applicationUUID.Scan(applicationID); err != nil {
		writeError(w, http.StatusBadRequest, "invalid application id")
		return
	}

	fileMountID := chi.URLParam(r, "fileMountId")
	var fileMountUUID pgtype.UUID
	if err := fileMountUUID.Scan(fileMountID); err != nil {
		writeError(w, http.StatusBadRequest, "invalid file mount id")
		return
	}

	if !h.canAccessApplication(r, applicationUUID) {
		writeError(w, http.StatusForbidden, "access denied")
		return
	}

	existing, err := h.queries.GetApplicationFileMount(r.Context(), fileMountUUID)
	if err != nil {
		writeError(w, http.StatusNotFound, "file mount not found")
		return
	}
	if existing.ApplicationID != applicationUUID {
		writeError(w, http.StatusNotFound, "file mount not found")
		return
	}

	var req updateFileMountRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}

	mode, err := validateFileMode(req.FileMode)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	// Keep the stored content when the client omits it (editing a secret's
	// metadata without re-sending the value); otherwise re-encrypt the new one.
	encrypted := existing.ContentEncrypted
	if req.Content != nil {
		encrypted, err = h.cfg.Keyring.Encrypt([]byte(*req.Content))
		if err != nil {
			writeServerError(w, r, "failed to encrypt content", err)
			return
		}
	}

	fm, err := h.queries.UpdateApplicationFileMount(r.Context(), generated.UpdateApplicationFileMountParams{
		ID:               fileMountUUID,
		ContentEncrypted: encrypted,
		IsSecret:         req.IsSecret,
		FileMode:         mode,
	})
	if err != nil {
		writeServerError(w, r, "failed to update file mount", err)
		return
	}

	h.markConfigChanged(r.Context(), applicationUUID)

	h.audit(r, "update_file_mount", "application_file_mount", fileMountID, map[string]any{
		"application_id": applicationID,
		"mount_path":     existing.MountPath,
		"is_secret":      req.IsSecret,
	})
	writeJSON(w, http.StatusOK, h.toFileMountResponse(fm))
}

//apidoc:tag applications/file-mounts
//apidoc:title Delete Mount
//apidoc:order 4
func (h *Handler) DeleteFileMount(w http.ResponseWriter, r *http.Request) {
	applicationID := chi.URLParam(r, "applicationId")
	var applicationUUID pgtype.UUID
	if err := applicationUUID.Scan(applicationID); err != nil {
		writeError(w, http.StatusBadRequest, "invalid application id")
		return
	}

	fileMountID := chi.URLParam(r, "fileMountId")
	var fileMountUUID pgtype.UUID
	if err := fileMountUUID.Scan(fileMountID); err != nil {
		writeError(w, http.StatusBadRequest, "invalid file mount id")
		return
	}

	if !h.canAccessApplication(r, applicationUUID) {
		writeError(w, http.StatusForbidden, "access denied")
		return
	}

	fm, err := h.queries.GetApplicationFileMount(r.Context(), fileMountUUID)
	if err != nil {
		writeError(w, http.StatusNotFound, "file mount not found")
		return
	}
	if fm.ApplicationID != applicationUUID {
		writeError(w, http.StatusNotFound, "file mount not found")
		return
	}

	if err := h.queries.DeleteApplicationFileMount(r.Context(), fileMountUUID); err != nil {
		writeServerError(w, r, "failed to delete file mount", err)
		return
	}

	h.markConfigChanged(r.Context(), applicationUUID)

	h.audit(r, "delete_file_mount", "application_file_mount", fileMountID, map[string]any{
		"application_id": applicationID,
		"mount_path":     fm.MountPath,
	})
	writeJSON(w, http.StatusOK, map[string]string{"status": "deleted"})
}
