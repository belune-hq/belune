package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/belune-hq/belune/internal/composeimport"
	"github.com/belune-hq/belune/internal/dbengine"
	"github.com/belune-hq/belune/internal/depwait"
	"github.com/belune-hq/belune/internal/naming"
	"github.com/belune-hq/belune/internal/proxy"
	"github.com/belune-hq/belune/internal/proxy/capability"
	"github.com/belune-hq/belune/internal/quota"
	"github.com/belune-hq/belune/internal/store/generated"
)

// composeSourceKind marks what a Compose import created.
const composeSourceKind = "compose-import"

// ComposeImportParams is one import to write.
type ComposeImportParams struct {
	// Plan is the server's own plan of the selection, never the client's.
	Plan *composeimport.Plan
	// Compose is the file's text, only hashed.
	Compose string

	// ProjectID targets an existing project; otherwise one is created from
	// ProjectName, owned by UserID, on ServerID.
	ProjectID   pgtype.UUID
	ProjectName string
	ServerID    pgtype.UUID

	UserID pgtype.UUID
	Role   string

	BeluneDir    string
	Capabilities capability.Set
	// Aliases is false on a Docker too old to give network aliases.
	Aliases bool
}

// ImportedResource is one thing an import created.
type ImportedResource struct {
	Service string `json:"service"`
	ID      string `json:"id"`
	// Scheduled is set on a database only: whether its provisioning was queued.
	// Nothing queues it later.
	Scheduled *bool `json:"scheduled,omitempty"`
}

// ComposeImportResult is what was written, and what the caller still has to queue
// once the transaction has committed.
type ComposeImportResult struct {
	ProjectID    pgtype.UUID
	NewProject   bool
	Applications []ImportedResource // network parents first
	Databases    []ImportedResource
	DatabaseIDs  []pgtype.UUID
	PortApps     []pgtype.UUID
	SourceRef    string
}

// ImportServiceError names the compose service a write was refused for.
type ImportServiceError struct {
	Service string
	Err     error
}

func (e *ImportServiceError) Error() string { return fmt.Sprintf("service %q: %s", e.Service, e.Err) }
func (e *ImportServiceError) Unwrap() error { return e.Err }

// ImportNeedsAdmin reports whether the plan's selection grants something only an
// administrator may, from a signed-in session.
func ImportNeedsAdmin(plan *composeimport.Plan) bool {
	return slices.ContainsFunc(plan.Services, func(s composeimport.PlannedService) bool {
		if !s.Include || s.Kind != composeimport.KindApplication {
			return false
		}
		a := s.App
		return len(a.HostMounts) > 0 || len(a.Ports) > 0 || len(a.Capabilities) > 0 || len(a.Devices) > 0 ||
			slices.ContainsFunc(a.Volumes, func(v composeimport.PlannedVolumeMount) bool { return v.ExternalName != "" })
	})
}

// ImportCompose writes a planned import: the project, its databases and its
// applications. It queues nothing. ⚠️ q must be a transaction, and any error must
// roll it back: no step is best-effort.
func (s *ApplicationService) ImportCompose(ctx context.Context, q *generated.Queries, databases *DatabaseService, p ComposeImportParams) (ComposeImportResult, error) {
	var res ComposeImportResult
	// The planner already refuses a member these. This does not rely on it.
	if p.Role != "admin" && ImportNeedsAdmin(p.Plan) {
		return res, &RefusalError{Status: http.StatusForbidden, Message: "this import needs an administrator"}
	}

	var apps, dbs []composeimport.PlannedService
	for _, svc := range p.Plan.Services {
		switch {
		case !svc.Include:
		case svc.Kind == composeimport.KindDatabase:
			dbs = append(dbs, svc)
		default:
			apps = append(apps, svc)
		}
	}
	if len(apps)+len(dbs) == 0 {
		return res, badRequest("every service is left out: there is nothing to import")
	}
	// A network child needs its parent's row. A child has no children of its own.
	slices.SortStableFunc(apps, func(a, b composeimport.PlannedService) int {
		rank := func(s composeimport.PlannedService) int {
			if s.App.NetworkParent != nil {
				return 1
			}
			return 0
		}
		return rank(a) - rank(b)
	})

	var project generated.Project
	var err error
	if p.ProjectID.Valid {
		if project, err = q.GetProject(ctx, p.ProjectID); err != nil {
			return res, &RefusalError{Status: http.StatusNotFound, Message: "project not found"}
		}
	} else {
		name := p.ProjectName
		if name == "" {
			name = p.Plan.ProjectName
		}
		base := naming.Slugify(name)
		if base == "" {
			name, base = "compose", "compose"
		}
		if project, err = CreateProjectWithUniqueSlug(ctx, q, name, base, p.UserID, p.ServerID); err != nil {
			return res, failed("failed to create project", err)
		}
		res.NewProject = true
	}
	res.ProjectID = project.ID

	var cpu float64
	var memory int64
	for _, svc := range apps {
		cpu += svc.App.CPULimit
		memory += svc.App.MemoryLimit
	}
	if len(apps) > 0 {
		if err := quota.NewService(q).CheckApplicationsCreate(ctx, project.ID, project.UserID, int64(len(apps)), cpu, memory); err != nil {
			return res, err
		}
	}

	sum := sha256.Sum256([]byte(p.Compose))
	label := p.Plan.ProjectName
	if len(label) > 200 {
		label = strings.ToValidUTF8(label[:200], "")
	}
	res.SourceRef = label + "@sha256:" + hex.EncodeToString(sum[:])[:12]

	// Application and database ids by the name the plan gives them, which is what
	// dependencies and network parents refer to.
	appIDs := map[string]pgtype.UUID{}
	dbIDs := map[string]pgtype.UUID{}

	for _, svc := range dbs {
		fail := func(err error) (ComposeImportResult, error) {
			return res, &ImportServiceError{Service: svc.Name, Err: err}
		}
		offer := svc.DatabaseOffer
		version := offer.Version
		if version == "" {
			version = dbengine.DefaultVersions[offer.Engine]
		}
		db, _, err := databases.CreateRecord(ctx, q, project, DatabaseRecordParams{
			Name: svc.App.Name, Type: offer.Engine, Version: version,
			User: offer.Credentials.User, Password: offer.Credentials.Password,
			DatabaseName: offer.Credentials.DatabaseName, RootPassword: offer.Credentials.RootPassword,
		})
		if err != nil {
			return fail(err)
		}
		if p.Aliases && offer.NetworkAlias != "" {
			if err := databases.SetNetworkAlias(ctx, q, db.ID, offer.NetworkAlias); err != nil {
				return fail(err)
			}
		}
		if err := StampSource(ctx, q, "database", db.ID, composeSourceKind, res.SourceRef); err != nil {
			return fail(err)
		}
		dbIDs[svc.App.Name] = db.ID
		res.DatabaseIDs = append(res.DatabaseIDs, db.ID)
		res.Databases = append(res.Databases, ImportedResource{Service: svc.Name, ID: uuidToString(db.ID)})
	}

	for _, svc := range apps {
		id, err := s.importApplication(ctx, q, project, svc.App, appIDs, p)
		if err != nil {
			return res, &ImportServiceError{Service: svc.Name, Err: err}
		}
		if err := StampSource(ctx, q, "application", id, composeSourceKind, res.SourceRef); err != nil {
			return res, &ImportServiceError{Service: svc.Name, Err: err}
		}
		appIDs[svc.App.Name] = id
		if len(svc.App.Ports) > 0 {
			res.PortApps = append(res.PortApps, id)
		}
		res.Applications = append(res.Applications, ImportedResource{Service: svc.Name, ID: uuidToString(id)})
	}

	// Once every target exists, with its run mode: a dependency's condition is
	// derived from it.
	for _, svc := range apps {
		fail := func(err error) (ComposeImportResult, error) {
			return res, &ImportServiceError{Service: svc.Name, Err: err}
		}
		id := appIDs[svc.App.Name]
		if len(svc.App.Dependencies) > 0 {
			in := DependenciesInput{CreatedBy: p.UserID}
			for _, d := range svc.App.Dependencies {
				ids := appIDs
				if d.Kind == depwait.KindDatabase {
					ids = dbIDs
				}
				target, ok := ids[d.Name]
				if !ok {
					return fail(badRequest(fmt.Sprintf("it depends on %q, which is not being imported", d.Name)))
				}
				in.Targets = append(in.Targets, DependencyTarget{Kind: d.Kind, TargetID: uuidToString(target)})
			}
			if _, err := s.SetDependencies(ctx, q, id, in); err != nil {
				return fail(err)
			}
		}
		if p.Aliases && svc.App.NetworkAlias != "" && svc.App.NetworkParent == nil {
			if err := s.SetNetworkAlias(ctx, q, id, svc.App.NetworkAlias); err != nil {
				return fail(err)
			}
		}
	}
	return res, nil
}

// importApplication writes one application and everything that is its own.
func (s *ApplicationService) importApplication(ctx context.Context, q *generated.Queries, project generated.Project, a *composeimport.PlannedApp, appIDs map[string]pgtype.UUID, p ComposeImportParams) (pgtype.UUID, error) {
	var none pgtype.UUID
	if err := ValidateSource(SourceFields{Type: "image", BuildType: "image", SourceImage: a.Image}); err != nil {
		return none, badRequest(err.Error())
	}
	app, err := s.CreateTx(ctx, q, CreateApplicationParams{
		ProjectID: project.ID, ProjectSlug: project.Slug, Name: a.Name, BaseSlug: naming.Slugify(a.Name),
		Type: "image", BuildType: "image", SourceImage: a.Image,
		CPULimit: a.CPULimit, MemoryLimit: a.MemoryLimit,
	})
	if err != nil {
		return none, failed("failed to create application", err)
	}

	if err := q.UpdateApplicationRuntime(ctx, generated.UpdateApplicationRuntimeParams{
		ID: app.ID, ReadonlyRootfs: a.ReadonlyRootfs, ContainerCaps: a.ContainerCaps,
	}); err != nil {
		return none, failed("failed to save the runtime profile", err)
	}
	if a.ContainerPort != 0 {
		if err := q.SetApplicationContainerPort(ctx, generated.SetApplicationContainerPortParams{
			ID: app.ID, ContainerPort: pgtype.Int4{Int32: int32(a.ContainerPort), Valid: true},
		}); err != nil {
			return none, failed("failed to save the container port", err)
		}
	}
	if hc := a.HealthCheck; hc != nil {
		params, err := ValidateHealthCheck(app.ID, HealthCheckInput{
			Type: "command", Command: hc.Command, IntervalSeconds: hc.IntervalSeconds,
			RetriesCount: hc.Retries, StartPeriodSeconds: hc.StartPeriodSeconds, TimeoutSeconds: hc.TimeoutSeconds,
		})
		if err != nil {
			return none, badRequest(err.Error())
		}
		if _, err := q.SetApplicationHealthCheck(ctx, params); err != nil {
			return none, failed("failed to save the health check", err)
		}
	}

	for _, e := range a.Env {
		if err := s.UpsertEnvVar(ctx, q, app.ID, e.Key, e.Value, e.Secret); err != nil {
			return none, err
		}
	}
	for _, v := range a.Volumes {
		if v.ExternalName == "" {
			_, err = s.CreateVolume(ctx, q, app.ID, v.Name, v.MountPath)
		} else {
			_, err = s.AdoptVolumeTx(ctx, q, generated.CreateApplicationVolumeParams{
				ApplicationID: app.ID, Name: v.Name, MountPath: v.MountPath,
				ExternalName: pgtype.Text{String: v.ExternalName, Valid: true},
			})
		}
		if err != nil {
			return none, fmt.Errorf("volume %s: %w", v.MountPath, err)
		}
	}
	for _, f := range a.FileMounts {
		if _, err := s.CreateFileMount(ctx, q, app.ID, FileMountInput{
			MountPath: f.MountPath, Content: f.Content, IsSecret: f.IsSecret, FileMode: f.FileMode,
		}); err != nil {
			return none, err
		}
	}
	for _, m := range a.HostMounts {
		readOnly := m.ReadOnly
		if _, err := s.CreateHostMount(ctx, q, app.ID, HostMountInput{
			HostPath: m.HostPath, MountPath: m.MountPath, ReadOnly: &readOnly,
			BeluneDir: p.BeluneDir, CreatedBy: p.UserID,
		}); err != nil {
			return none, err
		}
	}

	// After the volumes and host mounts, which limit how many instances may run.
	types, err := q.ListProcessTypesByApplication(ctx, app.ID)
	if err != nil {
		return none, failed("failed to read the process types", err)
	}
	web := slices.IndexFunc(types, func(t generated.ApplicationProcessType) bool { return t.Routable })
	if web < 0 {
		return none, failed("failed to find the web process", errors.New("no routable process type"))
	}
	replicas := int32(a.Replicas)
	// Argument lists as compose resolved them, never a shell string: nil keeps the
	// image's own, an empty entrypoint clears it.
	entrypoint, args := a.Entrypoint, a.Command
	if _, _, err := s.UpdateProcessTypeTx(ctx, q, app.ID, types[web].ID, ProcessTypePatch{
		ExecEntrypoint: &entrypoint, ExecArgs: &args, Replicas: &replicas,
	}); err != nil {
		return none, err
	}

	if len(a.Ports) > 0 {
		if _, _, err := s.SetPorts(ctx, q, app.ID, a.Ports, PortsOptions{Capabilities: p.Capabilities, CreatedBy: p.UserID}); err != nil {
			return none, err
		}
	}
	if _, err := s.SetRuntimeSettings(ctx, q, app.ID, a.RuntimeSettings); err != nil {
		return none, err
	}
	if _, _, err := s.SetPrivileges(ctx, q, app.ID, append([]string{}, a.Capabilities...), append([]string{}, a.Devices...)); err != nil {
		return none, err
	}
	if a.NetworkParent != nil {
		parent, ok := appIDs[*a.NetworkParent]
		if !ok {
			return none, badRequest(fmt.Sprintf("it shares the network of %q, which is not being imported", *a.NetworkParent))
		}
		if _, err := s.SetNetworkParent(ctx, q, app.ID, parent); err != nil {
			return none, err
		}
	}
	if a.RunMode == depwait.RunModeJob {
		if _, err := s.SetRunMode(ctx, q, app.ID, a.RunMode, nil); err != nil {
			return none, err
		}
	}

	// Rows only: the first deploy writes the routes.
	for _, d := range a.Domains {
		if a.RunMode == depwait.RunModeJob {
			return none, badRequest(depwait.JobRefusal("domains"))
		}
		if reason := HostTLSDisagreement(ctx, q, d.Hostname, proxy.SSLModeAutomatic, pgtype.UUID{}, pgtype.UUID{}, pgtype.UUID{}); reason != "" {
			return none, badRequest(reason)
		}
		row, err := q.GetApplication(ctx, app.ID)
		if err != nil {
			return none, failed("failed to read the application", err)
		}
		var port pgtype.Int4
		if d.Port != a.ContainerPort {
			port = pgtype.Int4{Int32: int32(d.Port), Valid: true}
		}
		if _, err := CreateDomainRow(ctx, q, row, generated.CreateDomainParams{
			ApplicationID: app.ID, Hostname: d.Hostname, SslEnabled: true, ForceHttps: true,
			SslMode: proxy.SSLModeAutomatic, Path: "/", ContainerPort: port,
		}); err != nil {
			return none, err
		}
	}
	return app.ID, nil
}
