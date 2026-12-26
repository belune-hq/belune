package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/belune-hq/belune/internal/build/buildkit"
	"github.com/belune-hq/belune/internal/config"
	"github.com/belune-hq/belune/internal/crowdsec"
	"github.com/belune-hq/belune/internal/naming"
	"github.com/belune-hq/belune/internal/netalias"
	"github.com/belune-hq/belune/internal/pkg/crypto"
	"github.com/belune-hq/belune/internal/runtime"
	"github.com/belune-hq/belune/internal/store/generated"
)

// AliasesUnsupported is what a user is told on a daemon older than Docker 28.
const AliasesUnsupported = "network aliases need Docker 28 or later"

// AliasPolicy decides which network aliases may be set and applied. The API, the
// Compose importer and the worker all ask it.
type AliasPolicy struct {
	queries *generated.Queries
	keyring *crypto.Keyring
	cfg     *config.Config
}

func NewAliasPolicy(queries *generated.Queries, keyring *crypto.Keyring, cfg *config.Config) *AliasPolicy {
	return &AliasPolicy{queries: queries, keyring: keyring, cfg: cfg}
}

// Supported reports whether rt's daemon can keep an alias off platform names.
func (p *AliasPolicy) Supported(ctx context.Context, rt runtime.ContainerRuntime) (bool, error) {
	version, err := rt.DaemonAPIVersion(ctx)
	if err != nil {
		return false, err
	}
	return netalias.Supported(version), nil
}

// Reserved are the bare hosts Belune dials, from its configuration and from the
// database, less those answered on its own network: gateway priority makes sure
// the API and Caddy resolve those there first. The exempt set is read from
// Docker, so an external database at a bare name is still reserved.
func (p *AliasPolicy) Reserved(ctx context.Context, rt runtime.ContainerRuntime) ([]string, error) {
	addresses, err := p.dialed(ctx)
	if err != nil {
		return nil, err
	}
	var exempt []string
	if p.cfg.APIContainerName != "" {
		slugs, err := p.queries.ListAllProjectSlugs(ctx)
		if err != nil {
			return nil, fmt.Errorf("listing projects: %w", err)
		}
		projectNetworks := map[string]bool{}
		for _, slug := range slugs {
			projectNetworks[naming.ProjectNetworkName(slug)] = true
		}
		exempt, err = rt.NetworkPeerNames(ctx, p.cfg.APIContainerName, func(network string) bool {
			return projectNetworks[network]
		})
		if err != nil {
			return nil, fmt.Errorf("listing Belune's own network: %w", err)
		}
	}
	var reserved []string
	for _, address := range addresses {
		if host := netalias.BareHost(address); host != "" && !slices.Contains(exempt, host) {
			reserved = append(reserved, host)
		}
	}
	slices.Sort(reserved)
	return slices.Compact(reserved), nil
}

// dialed lists every address Belune is configured to connect to.
func (p *AliasPolicy) dialed(ctx context.Context) ([]string, error) {
	c := p.cfg
	out := []string{
		c.RedisURL, buildkit.Host(), c.CaddyAdminURL, c.CaddyTLSProbeAddr, c.DashboardUpstream,
		crowdsec.APIURL, c.OTLPEndpoint, c.SMTPHost, c.PublicBaseURL, c.WebhookPublicURL,
	}
	// Parsed by the driver: a DSN may be `host=… port=…` and name fallbacks.
	if db, err := pgx.ParseConfig(c.DatabaseURL); err == nil {
		out = append(out, db.Host)
		for _, fallback := range db.Fallbacks {
			out = append(out, fallback.Host)
		}
	}
	stored, err := p.queries.ListStoredDialedURLs(ctx)
	if err != nil {
		return nil, fmt.Errorf("listing stored addresses: %w", err)
	}
	out = append(out, stored...)

	channels, err := p.queries.ListNotificationChannels(ctx)
	if err != nil {
		return nil, fmt.Errorf("listing notification channels: %w", err)
	}
	for _, channel := range channels {
		raw, err := p.keyring.Decrypt(channel.ConfigEncrypted)
		if err != nil {
			continue // it cannot be sent to either
		}
		var fields map[string]any
		if json.Unmarshal(raw, &fields) != nil {
			continue
		}
		for key, value := range fields {
			if s, ok := value.(string); ok && (strings.Contains(key, "url") || strings.Contains(key, "host")) {
				out = append(out, s)
			}
		}
	}
	return out, nil
}

// SecurePlatform makes sure Belune's own containers are on network below their
// own networks in priority. No alias may be applied where that fails.
func (p *AliasPolicy) SecurePlatform(ctx context.Context, rt runtime.ContainerRuntime, network string) error {
	for _, container := range []string{p.cfg.CaddyContainerName, p.cfg.APIContainerName} {
		if container == "" {
			continue
		}
		// A container that does not exist has no lookups to take over.
		if err := rt.ConnectContainerToNetwork(ctx, container, network); err != nil && !errors.Is(err, runtime.ErrContainerNotFound) {
			return err
		}
	}
	return nil
}

// Usable reports why a stored alias must not be applied to a container now: the
// daemon is too old, the name has since become one Belune dials, or the platform
// containers could not be secured. nil means apply it.
func (p *AliasPolicy) Usable(ctx context.Context, rt runtime.ContainerRuntime, network, alias string) error {
	if err := p.settable(ctx, rt, alias); err != nil {
		return err
	}
	return p.SecurePlatform(ctx, rt, network)
}

func (p *AliasPolicy) settable(ctx context.Context, rt runtime.ContainerRuntime, alias string) error {
	supported, err := p.Supported(ctx, rt)
	if err != nil {
		return failed("failed to ask Docker for its version", err)
	}
	if !supported {
		return badRequest(AliasesUnsupported)
	}
	reserved, err := p.Reserved(ctx, rt)
	if err != nil {
		return failed("failed to check the names Belune connects to", err)
	}
	if err := netalias.Validate(alias, reserved); err != nil {
		return badRequest(err.Error())
	}
	return nil
}

// aliasOwner is the one application or database an alias belongs to.
type aliasOwner struct {
	application, database pgtype.UUID
}

// claim records an alias for its owner, or clears it when alias is "". The name
// is unique within the project across applications and databases.
func (p *AliasPolicy) claim(ctx context.Context, q *generated.Queries, rt runtime.ContainerRuntime, projectID pgtype.UUID, owner aliasOwner, alias string) error {
	if alias == "" {
		var err error
		if owner.application.Valid {
			err = q.DeleteApplicationNetworkAlias(ctx, owner.application)
		} else {
			err = q.DeleteDatabaseNetworkAlias(ctx, owner.database)
		}
		if err != nil {
			return failed("failed to clear the network alias", err)
		}
		return nil
	}
	if err := p.settable(ctx, rt, alias); err != nil {
		return err
	}
	if holder, err := aliasHolder(ctx, q, projectID, owner, alias); err != nil {
		return err
	} else if holder != "" {
		return conflict(fmt.Sprintf("%q is already the network alias of %s in this project", alias, holder))
	}
	var err error
	if owner.application.Valid {
		err = q.SetApplicationNetworkAlias(ctx, generated.SetApplicationNetworkAliasParams{ProjectID: projectID, Alias: alias, ApplicationID: owner.application})
	} else {
		err = q.SetDatabaseNetworkAlias(ctx, generated.SetDatabaseNetworkAliasParams{ProjectID: projectID, Alias: alias, DatabaseID: owner.database})
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" {
		return conflict(fmt.Sprintf("%q is already a network alias in this project", alias))
	}
	if err != nil {
		return failed("failed to save the network alias", err)
	}
	return nil
}

// aliasHolder names whoever else holds alias in the project, or "".
func aliasHolder(ctx context.Context, q *generated.Queries, projectID pgtype.UUID, owner aliasOwner, alias string) (string, error) {
	rows, err := q.ListProjectNetworkAliases(ctx, projectID)
	if err != nil {
		return "", failed("failed to check the project's network aliases", err)
	}
	for _, row := range rows {
		switch {
		case row.Alias != alias,
			owner.application.Valid && row.ApplicationID == owner.application,
			owner.database.Valid && row.DatabaseID == owner.database:
			continue
		case row.ApplicationID.Valid:
			return "the application " + row.HolderName, nil
		default:
			return "the database " + row.HolderName, nil
		}
	}
	return "", nil
}

// SetAliasPolicy lets the service set network aliases.
func (s *ApplicationService) SetAliasPolicy(p *AliasPolicy) { s.aliases = p }

// SetNetworkAlias sets the extra name an application answers to on its project
// network, or clears it when alias is "". It takes effect at the next deploy.
// Member-level; see change_errors.go.
func (s *ApplicationService) SetNetworkAlias(ctx context.Context, q *generated.Queries, appID pgtype.UUID, alias string) error {
	app, err := s.TargetApplication(ctx, q, appID, ChangeNetworkAlias)
	if err != nil {
		return err
	}
	var rt runtime.ContainerRuntime
	if alias != "" {
		if app.NetworkParentID.Valid {
			return badRequest("an application running inside another's network has no address of its own, so it cannot have a network alias")
		}
		if rt, err = RuntimeForProject(ctx, s.queries, s.runtimes, app.ProjectID); err != nil {
			return failed("failed to reach Docker", err)
		}
	}
	return s.aliases.claim(ctx, q, rt, app.ProjectID, aliasOwner{application: appID}, alias)
}

// SetAliasPolicy lets the service set network aliases.
func (s *DatabaseService) SetAliasPolicy(p *AliasPolicy) { s.aliases = p }

// SetNetworkAlias records a database's alias, or clears it when alias is "".
// ApplyNetworkAlias then puts it on the running container. Member-level.
func (s *DatabaseService) SetNetworkAlias(ctx context.Context, q *generated.Queries, databaseID pgtype.UUID, alias string) error {
	db, err := q.GetDatabase(ctx, databaseID)
	if err != nil {
		return &RefusalError{Status: 404, Message: "database not found"}
	}
	var rt runtime.ContainerRuntime
	if alias != "" {
		if rt, err = RuntimeForProject(ctx, s.queries, s.runtimes, db.ProjectID); err != nil {
			return failed("failed to reach Docker", err)
		}
	}
	return s.aliases.claim(ctx, q, rt, db.ProjectID, aliasOwner{database: databaseID}, alias)
}

// ApplyNetworkAlias re-attaches a database's container with its stored alias,
// which drops its open connections once. A database with no container gets the
// alias when one is created.
func (s *DatabaseService) ApplyNetworkAlias(ctx context.Context, databaseID pgtype.UUID) error {
	db, err := s.queries.GetDatabase(ctx, databaseID)
	if err != nil {
		return err
	}
	project, err := s.queries.GetProject(ctx, db.ProjectID)
	if err != nil {
		return err
	}
	rt, err := RuntimeForProject(ctx, s.queries, s.runtimes, db.ProjectID)
	if err != nil {
		return err
	}
	// Below Docker 28 no alias is ever live, so there is nothing to add or remove.
	if supported, err := s.aliases.Supported(ctx, rt); err != nil || !supported {
		return err
	}
	network := naming.ProjectNetworkName(project.Slug)
	var names []string
	alias, err := s.queries.GetDatabaseNetworkAlias(ctx, databaseID)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
	case err != nil:
		return err
	default:
		if err := s.aliases.Usable(ctx, rt, network, alias); err != nil {
			return err
		}
		names = []string{alias}
	}
	return rt.SetNetworkAliases(ctx, db.Slug, network, names)
}
