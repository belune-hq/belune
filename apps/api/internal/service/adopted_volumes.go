package service

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/belune-hq/belune/internal/store"
	"github.com/belune-hq/belune/internal/store/generated"
)

var (
	ErrExternalVolumeName     = errors.New("external_name must be a literal Docker volume name, at most 255 characters")
	ErrExternalVolumeManaged  = errors.New("this volume belongs to Belune; choose an external volume")
	ErrExternalVolumeMissing  = errors.New("the external Docker volume does not exist")
	ErrExternalVolumeClaimed  = errors.New("this volume is already attached; one volume can belong to only one application")
	ErrExternalVolumeInUse    = errors.New("this volume is used by an external container; remove that container before adopting it")
	ErrExternalVolumeLocal    = errors.New("adopting volumes on remote servers is not supported")
	ErrExternalVolumeConflict = errors.New("a volume with this name or mount path already exists on this application")
)
var ErrExternalVolumeConsumer = errors.New("this volume is still mounted by another application or helper; reload or remove its old container before adopting it")

var externalVolumeName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]*$`)

// AdoptVolume never creates or relabels a volume. The lock must precede the
// existence check, or a prune with an older snapshot can remove it afterwards.
func (s *ApplicationService) AdoptVolume(ctx context.Context, params generated.CreateApplicationVolumeParams) (generated.ApplicationVolume, error) {
	var result generated.ApplicationVolume
	if err := checkExternalVolumeName(params.ExternalName); err != nil {
		return result, err
	}
	err := store.WithVolumeClaimsLock(ctx, s.db, func(ctx context.Context, q *generated.Queries) error {
		var err error
		result, err = s.adoptVolume(ctx, q, params)
		return err
	})
	return result, err
}

// AdoptVolumeTx is AdoptVolume inside the caller's transaction, which then holds
// the volume claims lock until it ends. ⚠️ q must be a transaction.
func (s *ApplicationService) AdoptVolumeTx(ctx context.Context, q *generated.Queries, params generated.CreateApplicationVolumeParams) (generated.ApplicationVolume, error) {
	if err := checkExternalVolumeName(params.ExternalName); err != nil {
		return generated.ApplicationVolume{}, err
	}
	if err := store.LockVolumeClaims(ctx, q); err != nil {
		return generated.ApplicationVolume{}, err
	}
	return s.adoptVolume(ctx, q, params)
}

func checkExternalVolumeName(external pgtype.Text) error {
	name := external.String
	if !external.Valid || len(name) > 255 || !externalVolumeName.MatchString(name) {
		return ErrExternalVolumeName
	}
	if strings.HasPrefix(name, "belune-") {
		return ErrExternalVolumeManaged
	}
	return nil
}

// adoptVolume runs with the claims lock held by q's transaction.
func (s *ApplicationService) adoptVolume(ctx context.Context, q *generated.Queries, params generated.CreateApplicationVolumeParams) (generated.ApplicationVolume, error) {
	var result generated.ApplicationVolume
	name := params.ExternalName.String
	app, err := q.GetApplicationWithProjectSlug(ctx, params.ApplicationID)
	if err != nil {
		return result, fmt.Errorf("get application for adoption: %w", err)
	}
	local, err := q.GetLocalServer(ctx)
	if err != nil {
		return result, fmt.Errorf("get local server: %w", err)
	}
	if app.ServerID != local.ID {
		return result, ErrExternalVolumeLocal
	}
	if _, err = q.GetExternalVolumeAttachment(ctx, params.ExternalName); err == nil {
		return result, ErrExternalVolumeClaimed
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return result, fmt.Errorf("read volume attachment: %w", err)
	}
	databases, err := q.ListAllDatabases(ctx)
	if err != nil {
		return result, fmt.Errorf("list database volume owners: %w", err)
	}
	for _, db := range databases {
		if db.Slug+"-vol" == name {
			return result, ErrExternalVolumeManaged
		}
	}
	rt, err := s.runtimes.Local(ctx)
	if err != nil {
		return result, fmt.Errorf("resolve adoption host: %w", err)
	}
	volumes, err := rt.ListVolumes(ctx)
	if err != nil {
		return result, fmt.Errorf("check external volume: %w", err)
	}
	found := false
	for _, v := range volumes {
		if v.Name == name {
			found = true
			if v.Labels["managed-by"] == "belune" || v.Labels["belune-data"] == "true" || v.Labels["belune-cache"] == "true" || v.Labels["belune-system"] != "" {
				return result, ErrExternalVolumeManaged
			}
		}
	}
	if !found {
		return result, ErrExternalVolumeMissing
	}
	containers, err := rt.ListAllContainers(ctx)
	if err != nil {
		return result, fmt.Errorf("check volume consumers: %w", err)
	}
	for _, c := range containers {
		for _, v := range c.VolumeNames {
			if v != name {
				continue
			}
			if c.Labels["managed-by"] != "belune" {
				return result, ErrExternalVolumeInUse
			}
			// Detaching a DB row does not remove a running container's mount. Only
			// this application's own retained mount can be reattached immediately.
			if c.Labels["application-id"] != uuidToString(params.ApplicationID) {
				return result, ErrExternalVolumeConsumer
			}
		}
	}
	if err := q.RegisterAdoptedVolume(ctx, name); err != nil {
		return result, fmt.Errorf("register adopted volume: %w", err)
	}
	result, err = q.CreateApplicationVolume(ctx, params)
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" {
		return result, ErrExternalVolumeConflict
	}
	return result, err
}
