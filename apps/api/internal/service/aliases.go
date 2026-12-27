package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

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
	"github.com/belune-hq/belune/internal/service/backup"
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

// Reserved are the bare hosts of every address Belune or Caddy dials, from the
// configuration and the database. Nothing is taken off for being on Belune's own
// network: with that container down, the lookup falls through to a project's.
func (p *AliasPolicy) Reserved(ctx context.Context) ([]string, error) {
	addresses, err := p.dialed(ctx)
	if err != nil {
		return nil, err
	}
	var reserved []string
	for _, address := range addresses {
		if host := netalias.BareHost(address); host != "" {
			reserved = append(reserved, host)
		}
	}
	slices.Sort(reserved)
	return slices.Compact(reserved), nil
}

// CheckAddress refuses to store an address that would have Belune dial a name
// an application or database already answers to. old are the addresses being
// replaced: a host already stored is left alone, so that old rows stay editable.
func (p *AliasPolicy) CheckAddress(ctx context.Context, runtimes runtime.Runtimes, old, updated []string) error {
	var known []string
	for _, address := range old {
		known = append(known, netalias.BareHost(address))
	}
	for _, address := range updated {
		host := netalias.BareHost(address)
		if host == "" || slices.Contains(known, host) {
			continue
		}
		isApplication, err := p.queries.FindNetworkAliasOwnerKind(ctx, host)
		if errors.Is(err, pgx.ErrNoRows) {
			if err := p.notStillAnswered(ctx, runtimes, host); err != nil {
				return err
			}
			continue
		}
		if err != nil {
			return failed("failed to check the network aliases", err)
		}
		owner := "a database's"
		if isApplication {
			owner = "an application's"
		}
		return badRequest(fmt.Sprintf("`%s` is %s network alias; Belune reaches applications by their domain or slug", host, owner))
	}
	return nil
}

// notStillAnswered covers a name the table has let go of but a container still
// carries. A minted name is skipped: no alias can be one, and it is on the
// application's containers by design.
func (p *AliasPolicy) notStillAnswered(ctx context.Context, runtimes runtime.Runtimes, host string) error {
	if netalias.Minted(host) {
		return nil
	}
	projects, err := p.queries.ListProjectNetworks(ctx)
	if err != nil {
		return failed("failed to list the projects", err)
	}
	for _, project := range projects {
		rt, err := RuntimeForProject(ctx, p.queries, runtimes, project.ID)
		if err != nil {
			return failed("failed to reach Docker", err)
		}
		holders, err := rt.NetworkAliasHolders(ctx, naming.ProjectNetworkName(project.Slug), host)
		if err != nil {
			return failed("failed to check which containers answer to the name", err)
		}
		if len(holders) > 0 {
			return badRequest(fmt.Sprintf("`%s` is still answered by the container %s; redeploy it, then try again", host, holders[0]))
		}
	}
	return nil
}

// configuredAddresses are the addresses Belune is configured to connect to
// without reading the database.
func configuredAddresses(c *config.Config) []string {
	out := []string{
		c.RedisURL, buildkit.Host(), c.CaddyAdminURL, c.CaddyTLSProbeAddr, c.DashboardUpstream,
		crowdsec.APIURLFor(c.PlatformDomain), c.OTLPEndpoint, c.SMTPHost, c.PublicBaseURL, c.WebhookPublicURL,
	}
	// The platform's remote backup storage, which the Remote Storage card can
	// set after startup. The .env value too: a blank saved one falls back to it.
	out = append(out, backup.LoadRemoteConfig(c).Endpoint, c.BackupS3Endpoint)
	// Read by the Docker and HTTP clients themselves.
	for _, name := range []string{"DOCKER_HOST", "HTTP_PROXY", "HTTPS_PROXY", "http_proxy", "https_proxy"} {
		out = append(out, os.Getenv(name))
	}
	// Parsed by the driver: a DSN may be `host=… port=…` and name fallbacks.
	if db, err := pgx.ParseConfig(c.DatabaseURL); err == nil {
		out = append(out, db.Host)
		for _, fallback := range db.Fallbacks {
			out = append(out, fallback.Host)
		}
	}
	return out
}

// dialed lists every address Belune connects to.
func (p *AliasPolicy) dialed(ctx context.Context) ([]string, error) {
	out := configuredAddresses(p.cfg)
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
		out = append(out, ChannelAddresses(raw)...)
	}
	return out, nil
}

// ChannelAddresses are the fields of a notification channel's config that
// Belune connects to.
func ChannelAddresses(config []byte) []string {
	var fields map[string]any
	if json.Unmarshal(config, &fields) != nil {
		return nil
	}
	var out []string
	for key, value := range fields {
		// The senders' decoding ignores case, so this must too.
		lower := strings.ToLower(key)
		if s, ok := value.(string); ok && (strings.Contains(lower, "url") || strings.Contains(lower, "host")) {
			out = append(out, s)
		}
	}
	return out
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
	reserved, err := p.Reserved(ctx)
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
	if err := stillAnswered(ctx, q, rt, projectID, owner, alias); err != nil {
		return err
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

// stillAnswered refuses a name that a container other than the owner's still
// carries: one whose alias was changed or cleared and could not be re-attached.
// It would share the name's traffic. Docker, not the table, is the truth here.
func stillAnswered(ctx context.Context, q *generated.Queries, rt runtime.ContainerRuntime, projectID pgtype.UUID, owner aliasOwner, alias string) error {
	project, err := q.GetProject(ctx, projectID)
	if err != nil {
		return failed("failed to read the project", err)
	}
	holders, err := rt.NetworkAliasHolders(ctx, naming.ProjectNetworkName(project.Slug), alias)
	if err != nil {
		return failed("failed to check which containers answer to the alias", err)
	}
	if len(holders) == 0 {
		return nil
	}
	var own []string
	if owner.database.Valid {
		db, err := q.GetDatabase(ctx, owner.database)
		if err != nil {
			return failed("failed to read the database", err)
		}
		own = []string{db.Slug}
	} else {
		instances, err := q.ListInstancesByApplication(ctx, owner.application)
		if err != nil {
			return failed("failed to list the application's containers", err)
		}
		for _, instance := range instances {
			own = append(own, instance.ContainerName)
		}
	}
	for _, holder := range holders {
		if !slices.Contains(own, holder) {
			return conflict(fmt.Sprintf("%q is still answered by the container %s; redeploy it, then try again", alias, holder))
		}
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
// network, or clears it when alias is "". ApplyNetworkAlias then puts it on the
// running containers. Member-level; see change_errors.go.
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
		if rt, err = RuntimeForProject(ctx, q, s.runtimes, app.ProjectID); err != nil {
			return failed("failed to reach Docker", err)
		}
	}
	return s.aliases.claim(ctx, q, rt, app.ProjectID, aliasOwner{application: appID}, alias)
}

// One apply at a time, each reading the stored alias: the last save wins.
var aliasApply sync.Mutex

// Re-attaching a container outlives any request.
const aliasStepTimeout = 10 * time.Second

// ApplyNetworkAlias re-attaches an application's containers with its stored
// alias, which drops their open connections on the project network once. Only
// routable containers answer to it. previous is the alias being replaced.
func (s *ApplicationService) ApplyNetworkAlias(ctx context.Context, appID pgtype.UUID, previous string) error {
	aliasApply.Lock()
	defer aliasApply.Unlock()

	app, err := s.queries.GetApplication(ctx, appID)
	if err != nil {
		return err
	}
	project, err := s.queries.GetProject(ctx, app.ProjectID)
	if err != nil {
		return err
	}
	rt, err := RuntimeForProject(ctx, s.queries, s.runtimes, app.ProjectID)
	if err != nil {
		return err
	}
	// Below Docker 28 no alias is ever live, so there is nothing to add or remove.
	if supported, err := s.aliases.Supported(ctx, rt); err != nil || !supported {
		return err
	}
	network := naming.ProjectNetworkName(project.Slug)
	// The whole list is replaced, so the slug goes first: siblings and the proxy
	// reach a routable container by it (the deploy worker's routableAliases).
	names := []string{app.Slug}
	// An alias that may not be applied is left off, and whatever the containers
	// carry is still replaced: returning early would leave the old names live.
	var refusal error
	alias, err := s.queries.GetApplicationNetworkAlias(ctx, appID)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
	case err != nil:
		return err
	default:
		if refusal = s.aliases.Usable(ctx, rt, network, alias); refusal != nil {
			alias = ""
		} else {
			names = append(names, alias)
		}
	}
	instances, err := s.queries.ListInstancesWithProcessTypeByApplication(ctx, appID)
	if err != nil {
		return err
	}
	var containers []string
	for _, instance := range instances {
		if instance.ProcessTypeRoutable {
			containers = append(containers, instance.ContainerName)
		}
	}
	// Also any container still on the old name that no instance row lists, such
	// as one a rolling deploy has not removed yet.
	if previous != "" && previous != alias {
		stale, err := rt.NetworkAliasHolders(ctx, network, previous)
		if err != nil {
			return err
		}
		for _, name := range stale {
			if !slices.Contains(containers, name) {
				containers = append(containers, name)
			}
		}
	}
	// Every container is tried: one failure must not leave the rest on the old name.
	failures := []error{refusal}
	for _, container := range containers {
		step, cancel := context.WithTimeout(ctx, aliasStepTimeout)
		failures = append(failures, rt.SetNetworkAliases(step, container, network, names))
		cancel()
	}
	return errors.Join(failures...)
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
		if rt, err = RuntimeForProject(ctx, q, s.runtimes, db.ProjectID); err != nil {
			return failed("failed to reach Docker", err)
		}
	}
	return s.aliases.claim(ctx, q, rt, db.ProjectID, aliasOwner{database: databaseID}, alias)
}

// ApplyNetworkAlias re-attaches a database's container with its stored alias,
// which drops its open connections once. A database with no container gets the
// alias when one is created.
func (s *DatabaseService) ApplyNetworkAlias(ctx context.Context, databaseID pgtype.UUID) error {
	aliasApply.Lock()
	defer aliasApply.Unlock()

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
	var refusal error // the alias is left off, and the old name still replaced
	alias, err := s.queries.GetDatabaseNetworkAlias(ctx, databaseID)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
	case err != nil:
		return err
	default:
		if refusal = s.aliases.Usable(ctx, rt, network, alias); refusal == nil {
			names = []string{alias}
		}
	}
	step, cancel := context.WithTimeout(ctx, aliasStepTimeout)
	defer cancel()
	return errors.Join(refusal, rt.SetNetworkAliases(step, db.Slug, network, names))
}
