package service

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/belune-hq/belune/internal/appvalidate"
	"github.com/belune-hq/belune/internal/naming"
	"github.com/belune-hq/belune/internal/store/generated"
)

// The single-row writers of an application's own configuration. Like the Set*
// methods (see change_errors.go) they check no role, write no audit row, stamp no
// marker, and use q for every read and write.

// UpsertEnvVar encrypts and stores one variable.
func (s *ApplicationService) UpsertEnvVar(ctx context.Context, q *generated.Queries, appID pgtype.UUID, key, value string, secret bool) error {
	encrypted, err := s.keyring.Encrypt([]byte(value))
	if err != nil {
		return failed("failed to encrypt env var", err)
	}
	if _, err := q.UpsertEnvVar(ctx, generated.UpsertEnvVarParams{
		ApplicationID: appID, Key: key, ValueEncrypted: encrypted, IsSecret: secret,
	}); err != nil {
		return failed("failed to save env var", err)
	}
	return nil
}

// FileMountInput is one file written into the container.
type FileMountInput struct {
	MountPath string
	Content   string
	IsSecret  bool
	FileMode  string
}

// CreateFileMount validates, encrypts and stores one file mount.
func (s *ApplicationService) CreateFileMount(ctx context.Context, q *generated.Queries, appID pgtype.UUID, in FileMountInput) (generated.ApplicationFileMount, error) {
	var none generated.ApplicationFileMount
	if err := appvalidate.FilePath(in.MountPath); err != nil {
		return none, badRequest(err.Error())
	}
	mode, err := appvalidate.FileMode(in.FileMode)
	if err != nil {
		return none, badRequest(err.Error())
	}
	encrypted, err := s.keyring.Encrypt([]byte(in.Content))
	if err != nil {
		return none, failed("failed to encrypt content", err)
	}
	fm, err := q.CreateApplicationFileMount(ctx, generated.CreateApplicationFileMountParams{
		ApplicationID:    appID,
		MountPath:        in.MountPath,
		ContentEncrypted: encrypted,
		IsSecret:         in.IsSecret,
		FileMode:         mode,
	})
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return none, conflict("a file mount already exists at this path")
		}
		return none, failed("failed to create file mount", err)
	}
	return fm, nil
}

// CreateVolume adds a new managed volume.
func (s *ApplicationService) CreateVolume(ctx context.Context, q *generated.Queries, appID pgtype.UUID, name, mountPath string) (generated.ApplicationVolume, error) {
	var none generated.ApplicationVolume
	// name is stored already-slugified and doubles as the Docker volume-name
	// component, so it must be non-empty and unique per application.
	nameSlug := naming.Slugify(name)
	if nameSlug == "" {
		return none, badRequest("name is required and must contain alphanumeric characters")
	}
	if len(nameSlug) > appvalidate.MaxVolumeNameLength {
		return none, badRequest("name is too long")
	}
	if err := ValidateMountPath(mountPath); err != nil {
		return none, badRequest(err.Error())
	}
	vol, err := q.CreateApplicationVolume(ctx, generated.CreateApplicationVolumeParams{
		ApplicationID: appID,
		Name:          nameSlug,
		MountPath:     mountPath,
	})
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return none, conflict("a volume with this name or mount path already exists on this application")
		}
		return none, failed("failed to create volume", err)
	}
	return vol, nil
}

// StampSource records how an application or a database was created.
func StampSource(ctx context.Context, q *generated.Queries, kind string, id pgtype.UUID, sourceKind, ref string) error {
	source := pgtype.Text{String: sourceKind, Valid: true}
	sourceRef := pgtype.Text{String: ref, Valid: true}
	if kind == "database" {
		return q.UpdateDatabaseSource(ctx, generated.UpdateDatabaseSourceParams{ID: id, SourceKind: source, SourceRef: sourceRef})
	}
	return q.UpdateApplicationSource(ctx, generated.UpdateApplicationSourceParams{ID: id, SourceKind: source, SourceRef: sourceRef})
}
