package handler

import (
	"context"
	"encoding/json"
	"github.com/jackc/pgx/v5/pgtype"
	"log/slog"

	"github.com/belune-hq/belune/internal/runtime"
	"github.com/belune-hq/belune/internal/service"
	"github.com/belune-hq/belune/internal/store/generated"
)

// applicationResponse is the wire shape of an application.
//
// It exists because handlers used to return the generated row verbatim, which
// shipped four secret columns to the browser on every fetch: the webhook
// secret in plaintext, the encrypted git credentials, and both deploy-hook
// token columns. None of them are needed to render anything — the UI only
// needs to know *whether* each is set — so they are replaced by booleans and
// the values themselves are reachable only through audited reveal endpoints.
//
// Fields are listed explicitly rather than embedded: embedding would carry any
// column added later straight to the client, which is how the leak happened in
// the first place.
type applicationResponse struct {
	ID                    pgtype.UUID        `json:"id"`
	ProjectID             pgtype.UUID        `json:"project_id"`
	Name                  string             `json:"name"`
	Slug                  string             `json:"slug"`
	Type                  string             `json:"type"`
	SourceRepo            pgtype.Text        `json:"source_repo"`
	SourceImage           pgtype.Text        `json:"source_image"`
	DockerfilePath        pgtype.Text        `json:"dockerfile_path"`
	RootDirectory         pgtype.Text        `json:"root_directory"`
	BuildType             string             `json:"build_type"`
	BuildTypeOverride     pgtype.Text        `json:"build_type_override"`
	BuilderImage          pgtype.Text        `json:"builder_image"`
	CustomBuildpacks      []byte             `json:"custom_buildpacks"`
	CpuLimit              float64            `json:"cpu_limit"`
	MemoryLimit           int64              `json:"memory_limit"`
	AutoDeployBranch      pgtype.Text        `json:"auto_deploy_branch"`
	Status                string             `json:"status"`
	HealthCheckPath       pgtype.Text        `json:"health_check_path"`
	CreatedAt             pgtype.Timestamptz `json:"created_at"`
	UpdatedAt             pgtype.Timestamptz `json:"updated_at"`
	ParentApplicationID   pgtype.UUID        `json:"parent_application_id"`
	Branch                pgtype.Text        `json:"branch"`
	PreviewBranchPattern  pgtype.Text        `json:"preview_branch_pattern"`
	PreviewDomainTemplate pgtype.Text        `json:"preview_domain_template"`
	LastActivityAt        pgtype.Timestamptz `json:"last_activity_at"`
	GitIntegrationID      pgtype.UUID        `json:"git_integration_id"`
	SourceKind            pgtype.Text        `json:"source_kind"`
	SourceRef             pgtype.Text        `json:"source_ref"`
	ReadonlyRootfs        bool               `json:"readonly_rootfs"`
	RuntimeSettings       json.RawMessage    `json:"runtime_settings"`
	ContainerCaps         string             `json:"container_caps"`
	// AdditionalCapabilities and Devices are admin-set (PUT …/privileges) and readable
	// by every member, so what an application runs with is never hidden from them.
	AdditionalCapabilities []string `json:"additional_capabilities"`
	Devices                []string `json:"devices"`
	// NetworkParentID is the application whose network this one is set to run inside.
	NetworkParentID pgtype.UUID `json:"network_parent_id"`
	// NetworkParent is that application, with its status: a child is only reachable
	// while its parent is up.
	NetworkParent *networkParentRef `json:"network_parent"`
	// NetworkChildren are the applications running inside this one's network.
	NetworkChildren []networkChildRef `json:"network_children"`
	// RunMode is "service" (runs continuously) or "job" (runs once per deploy).
	RunMode                   string      `json:"run_mode"`
	JobTimeoutSeconds         pgtype.Int4 `json:"job_timeout_seconds"`
	ContainerPort             pgtype.Int4 `json:"container_port"`
	HealthCheckTimeoutSeconds pgtype.Int4 `json:"health_check_timeout_seconds"`
	HealthCheckExpectStatus   pgtype.Int4 `json:"health_check_expect_status"`

	HealthCheckType               string      `json:"health_check_type"`
	HealthCheckCommand            pgtype.Text `json:"health_check_command"`
	HealthCheckIntervalSeconds    pgtype.Int4 `json:"health_check_interval_seconds"`
	HealthCheckRetries            pgtype.Int4 `json:"health_check_retries"`
	HealthCheckStartPeriodSeconds pgtype.Int4 `json:"health_check_start_period_seconds"`

	// Presence flags standing in for the secrets themselves.
	HasWebhookSecret         bool        `json:"has_webhook_secret"`
	HasGitCredentials        bool        `json:"has_git_credentials"`
	HasRegistryCredentials   bool        `json:"has_registry_credentials"`
	RegistryUsername         pgtype.Text `json:"registry_username"`
	RegistryCredentialSource string      `json:"registry_credential_source,omitempty"`
	// Response metadata only: derive once with the same parser used for pulls.
	RegistryHost      string `json:"registry_host,omitempty"`
	DeployHookEnabled bool   `json:"deploy_hook_enabled"`

	LastDeployedAt pgtype.Timestamptz `json:"last_deployed_at"`

	// PendingChange is derived rather than raw so every caller agrees on the
	// answer: "source", "config", or "" for nothing pending. Deriving it here
	// also keeps the application list correct without a per-row deployment
	// query, which a client-side rule would have needed.
	PendingChange   string             `json:"pending_change"`
	ConfigChangedAt pgtype.Timestamptz `json:"config_changed_at"`
	SourceChangedAt pgtype.Timestamptz `json:"source_changed_at"`
}

// toApplicationResponse masks an application row for the wire.
func toApplicationResponse(a generated.Application) applicationResponse {
	host := ""
	if a.Type == "image" {
		host, _ = runtime.RegistryHost(a.SourceImage.String)
	}
	return applicationResponse{
		RegistryHost:              host,
		ID:                        a.ID,
		ProjectID:                 a.ProjectID,
		Name:                      a.Name,
		Slug:                      a.Slug,
		Type:                      a.Type,
		SourceRepo:                a.SourceRepo,
		SourceImage:               a.SourceImage,
		DockerfilePath:            a.DockerfilePath,
		RootDirectory:             a.RootDirectory,
		BuildType:                 a.BuildType,
		BuildTypeOverride:         a.BuildTypeOverride,
		BuilderImage:              a.BuilderImage,
		CustomBuildpacks:          a.CustomBuildpacks,
		CpuLimit:                  a.CpuLimit,
		MemoryLimit:               a.MemoryLimit,
		AutoDeployBranch:          a.AutoDeployBranch,
		Status:                    a.Status,
		HealthCheckPath:           a.HealthCheckPath,
		CreatedAt:                 a.CreatedAt,
		UpdatedAt:                 a.UpdatedAt,
		ParentApplicationID:       a.ParentApplicationID,
		Branch:                    a.Branch,
		PreviewBranchPattern:      a.PreviewBranchPattern,
		PreviewDomainTemplate:     a.PreviewDomainTemplate,
		LastActivityAt:            a.LastActivityAt,
		GitIntegrationID:          a.GitIntegrationID,
		SourceKind:                a.SourceKind,
		SourceRef:                 a.SourceRef,
		ReadonlyRootfs:            a.ReadonlyRootfs,
		RuntimeSettings:           runtimeSettingsJSON(a.RuntimeSettings),
		ContainerCaps:             a.ContainerCaps,
		AdditionalCapabilities:    nonNil(a.AdditionalCapabilities),
		Devices:                   nonNil(a.Devices),
		NetworkParentID:           a.NetworkParentID,
		NetworkChildren:           []networkChildRef{},
		RunMode:                   a.RunMode,
		JobTimeoutSeconds:         a.JobTimeoutSeconds,
		ContainerPort:             a.ContainerPort,
		HealthCheckTimeoutSeconds: a.HealthCheckTimeoutSeconds,
		HealthCheckExpectStatus:   a.HealthCheckExpectStatus,

		HealthCheckType:               a.HealthCheckType,
		HealthCheckCommand:            a.HealthCheckCommand,
		HealthCheckIntervalSeconds:    a.HealthCheckIntervalSeconds,
		HealthCheckRetries:            a.HealthCheckRetries,
		HealthCheckStartPeriodSeconds: a.HealthCheckStartPeriodSeconds,

		// Either column counts — a row may not be backfilled yet.
		HasWebhookSecret:       len(a.WebhookSecretEncrypted) > 0 || (a.WebhookSecret.Valid && a.WebhookSecret.String != ""),
		HasGitCredentials:      len(a.GitCredentialsEncrypted) > 0,
		HasRegistryCredentials: len(a.RegistryPasswordEncrypted) > 0,
		RegistryUsername:       a.RegistryUsername,
		DeployHookEnabled:      len(a.DeployHookTokenHash) > 0,

		LastDeployedAt:  a.LastDeployedAt,
		PendingChange:   service.ApplicationPendingChange(a),
		ConfigChangedAt: a.ConfigChangedAt,
		SourceChangedAt: a.SourceChangedAt,
	}
}

type networkParentRef struct {
	ID     pgtype.UUID `json:"id"`
	Name   string      `json:"name"`
	Status string      `json:"status"`
}

type networkChildRef struct {
	ID   pgtype.UUID `json:"id"`
	Name string      `json:"name"`
}

// networkParentOf is the parent an application is tied to: the one it is set to
// join, or the one it still runs inside until its next deploy.
func networkParentOf(a generated.Application) pgtype.UUID {
	if a.NetworkParentID.Valid {
		return a.NetworkParentID
	}
	return a.NetworkJoinedID
}

// applicationView is toApplicationResponse with the shared network filled in. A
// failed lookup leaves it empty rather than failing a request that already
// succeeded.
func (h *Handler) applicationView(ctx context.Context, a generated.Application) applicationResponse {
	out := toApplicationResponse(a)
	parent, children, err := h.sharedNetwork(ctx, a)
	if err != nil {
		slog.Warn("could not read the application's shared network", "application_id", uuidToString(a.ID), "error", err)
		return out
	}
	if parent != nil {
		out.NetworkParent = &networkParentRef{ID: parent.ID, Name: parent.Name, Status: parent.Status}
	}
	for _, c := range children {
		out.NetworkChildren = append(out.NetworkChildren, networkChildRef{ID: c.ID, Name: c.Name})
	}
	return out
}

// toApplicationResponses maps one project's applications for the wire. A network
// parent is always in the same project, so the list answers it without a query.
func toApplicationResponses(apps []generated.Application) []applicationResponse {
	byID := make(map[pgtype.UUID]generated.Application, len(apps))
	for _, a := range apps {
		byID[a.ID] = a
	}
	out := make([]applicationResponse, 0, len(apps))
	for _, a := range apps {
		r := toApplicationResponse(a)
		if p, ok := byID[networkParentOf(a)]; ok {
			r.NetworkParent = &networkParentRef{ID: p.ID, Name: p.Name, Status: p.Status}
		}
		for _, c := range apps {
			if networkParentOf(c) == a.ID {
				r.NetworkChildren = append(r.NetworkChildren, networkChildRef{ID: c.ID, Name: c.Name})
			}
		}
		out = append(out, r)
	}
	return out
}

// runtimeSettingsJSON passes the stored document through, never null: a client
// reading a row that predates the column still gets an object.
func runtimeSettingsJSON(raw []byte) json.RawMessage {
	if len(raw) == 0 {
		return json.RawMessage(`{}`)
	}
	return json.RawMessage(raw)
}

// nonNil keeps an empty list serialising as [] rather than null.
func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}
