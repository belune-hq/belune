package service

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/compose-spec/compose-go/v2/types"
	"github.com/docker/docker/api/types/versions"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/belune-hq/belune/internal/appvalidate"
	"github.com/belune-hq/belune/internal/composeimport"
	"github.com/belune-hq/belune/internal/netalias"
	"github.com/belune-hq/belune/internal/runtime"
)

// ErrDockerProbe means Docker could not be asked. Guessing that a volume is new
// would plan an empty one beside the user's data, so planning fails.
var ErrDockerProbe = errors.New("could not ask Docker about volumes and version; is it reachable?")

// ComposeFacts gathers what planning an import needs to know about this server.
// It reads only. projectID is not valid when the import is into a new project.
func (s *ApplicationService) ComposeFacts(ctx context.Context, projectID pgtype.UUID, p *types.Project) (composeimport.Facts, error) {
	f := composeimport.Facts{
		ExistingVolumes: map[string]composeimport.VolumeFact{},
		ProjectAliases:  map[string]string{},
		HostPorts:       map[string]string{},
	}

	if projectID.Valid {
		apps, err := s.queries.ListApplicationsByProject(ctx, projectID)
		if err != nil {
			return f, fmt.Errorf("listing applications: %w", err)
		}
		for _, a := range apps {
			f.ProjectAliases[a.Name] = "an application"
		}
		databases, err := s.queries.ListDatabasesByProject(ctx, projectID)
		if err != nil {
			return f, fmt.Errorf("listing databases: %w", err)
		}
		for _, d := range databases {
			f.ProjectAliases[d.Name] = "a database"
		}
	}

	withPorts, err := s.queries.ListApplicationIDsWithPorts(ctx)
	if err != nil {
		return f, fmt.Errorf("listing published ports: %w", err)
	}
	for _, id := range withPorts {
		ports, err := s.queries.ListApplicationPorts(ctx, id)
		if err != nil {
			return f, fmt.Errorf("listing published ports: %w", err)
		}
		for _, port := range ports {
			f.HostPorts[fmt.Sprintf("%s/%d", port.Protocol, port.HostPort)] = "an application"
		}
	}
	databases, err := s.queries.ListAllDatabases(ctx)
	if err != nil {
		return f, fmt.Errorf("listing databases: %w", err)
	}
	for _, d := range databases {
		if d.HostPort.Valid {
			f.HostPorts[fmt.Sprintf("tcp/%d", d.HostPort.Int32)] = "a database"
		}
	}

	var rt runtime.ContainerRuntime
	if projectID.Valid {
		rt, err = RuntimeForProject(ctx, s.queries, s.runtimes, projectID)
	} else {
		rt, err = s.runtimes.Local(ctx)
	}
	if err != nil {
		return f, fmt.Errorf("%w: %w", ErrDockerProbe, err)
	}
	version, err := rt.DaemonAPIVersion(ctx)
	if err != nil {
		return f, fmt.Errorf("%w: %w", ErrDockerProbe, err)
	}
	f.AliasesSupported = !versions.LessThan(version, netalias.MinDockerAPI)

	names := map[string]bool{}
	for _, svc := range p.Services {
		for _, v := range svc.Volumes {
			// A name the daemon would not accept is never sent to it; the plan refuses it.
			if decl, ok := p.Volumes[v.Source]; ok && v.Type == types.VolumeTypeVolume && appvalidate.DockerVolumeName(decl.Name) {
				names[decl.Name] = true
			}
		}
	}
	if len(names) == 0 {
		return f, nil
	}

	owners := map[string]composeimport.VolumeFact{}
	attached, err := s.queries.ListApplicationVolumeOwners(ctx)
	if err != nil {
		return f, fmt.Errorf("listing volume owners: %w", err)
	}
	for _, a := range attached {
		if a.ExternalName.Valid {
			owners[a.ExternalName.String] = composeimport.VolumeFact{
				ClaimedBy: a.ApplicationName, ClaimedInTarget: projectID.Valid && a.ProjectID == projectID,
			}
		}
	}
	for _, d := range databases {
		owners[d.Slug+"-vol"] = composeimport.VolumeFact{
			ClaimedBy: d.Name, ClaimedInTarget: projectID.Valid && d.ProjectID == projectID,
		}
	}

	for _, name := range slices.Sorted(maps.Keys(names)) {
		volume, err := rt.InspectVolume(ctx, name)
		if err != nil {
			return f, fmt.Errorf("%w: %w", ErrDockerProbe, err)
		}
		fact := owners[name]
		if volume != nil {
			fact.Exists = true
			labels := volume.Labels
			fact.Managed = labels["managed-by"] == "belune" || labels["belune-data"] == "true" ||
				labels["belune-cache"] == "true" || labels["belune-system"] != ""
		}
		f.ExistingVolumes[name] = fact
	}
	return f, nil
}
