package service

import (
	"context"
	"errors"
	"net/http"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/belune-hq/belune/internal/hostmount"
	"github.com/belune-hq/belune/internal/store/generated"
)

const mountPathTaken = "this container path is already used by a volume, file mount or host path mount on this application"

// HostMountInput is one host path mount to add.
type HostMountInput struct {
	HostPath  string
	MountPath string
	// ReadOnly defaults to true when nil: the safe choice must be the lazy one.
	ReadOnly *bool
	// BeluneDir is the install directory (config.BeluneDir), which the deny list protects.
	BeluneDir string
	CreatedBy pgtype.UUID
}

// CreateHostMount adds a host path mount. Admin + session at the route; see
// change_errors.go. The host directory is never created, checked or touched.
func (s *ApplicationService) CreateHostMount(ctx context.Context, q *generated.Queries, appID pgtype.UUID, in HostMountInput) (generated.ApplicationHostMount, error) {
	var none generated.ApplicationHostMount
	if _, err := s.TargetApplication(ctx, q, appID, ChangeHostMounts); err != nil {
		return none, err
	}
	if err := hostmount.Validate(in.HostPath, in.BeluneDir); err != nil {
		return none, badRequest(err.Error())
	}
	if err := ValidateMountPath(in.MountPath); err != nil {
		return none, badRequest(err.Error())
	}
	readOnly := true
	if in.ReadOnly != nil {
		readOnly = *in.ReadOnly
	}

	// A container path may be used once across volumes, file mounts and host mounts;
	// Docker would otherwise fail the deploy with "Duplicate mount point".
	clash, err := mountPathInUse(ctx, q, appID, in.MountPath)
	if err != nil {
		return none, failed("failed to check mount paths", err)
	}
	if clash {
		return none, conflict(mountPathTaken)
	}

	// A read-write host path is shared by every container, so it cannot coexist with
	// more than one replica (mirrors validateScale's rule for volumes).
	if !readOnly {
		types, err := q.ListProcessTypesByApplication(ctx, appID)
		if err != nil {
			return none, failed("failed to check replicas", err)
		}
		for _, pt := range types {
			if pt.Replicas > 1 {
				return none, conflict("this application runs more than one replica, and a read-write host path would be written by every container at once; scale to 1 or mount it read-only")
			}
		}
	}

	m, err := q.CreateApplicationHostMount(ctx, generated.CreateApplicationHostMountParams{
		ApplicationID: appID,
		HostPath:      in.HostPath,
		MountPath:     in.MountPath,
		ReadOnly:      readOnly,
		CreatedBy:     in.CreatedBy,
	})
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return none, conflict(mountPathTaken)
		}
		return none, failed("failed to create host mount", err)
	}
	return m, nil
}

// DeleteHostMount removes one mount of this application, returning the removed row.
// Row only: the host directory is never touched.
func (s *ApplicationService) DeleteHostMount(ctx context.Context, q *generated.Queries, appID, mountID pgtype.UUID) (generated.ApplicationHostMount, error) {
	m, err := q.GetApplicationHostMount(ctx, mountID)
	// The mount must belong to the application in the path.
	if err != nil || m.ApplicationID != appID {
		return generated.ApplicationHostMount{}, &RefusalError{Status: http.StatusNotFound, Message: "host mount not found"}
	}
	if err := q.DeleteApplicationHostMount(ctx, mountID); err != nil {
		return generated.ApplicationHostMount{}, failed("failed to delete host mount", err)
	}
	return m, nil
}

// mountPathInUse reports whether the container path is taken by any of the
// application's volumes, file mounts or host mounts.
func mountPathInUse(ctx context.Context, q *generated.Queries, appID pgtype.UUID, mountPath string) (bool, error) {
	vols, err := q.ListApplicationVolumes(ctx, appID)
	if err != nil {
		return false, err
	}
	for _, v := range vols {
		if v.MountPath == mountPath {
			return true, nil
		}
	}
	fms, err := q.ListApplicationFileMounts(ctx, appID)
	if err != nil {
		return false, err
	}
	for _, f := range fms {
		if f.MountPath == mountPath {
			return true, nil
		}
	}
	hms, err := q.ListApplicationHostMounts(ctx, appID)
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
