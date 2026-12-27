package service_test

// The bundled services' names: what is dialed, and so what stays reserved, with
// and without the platform domain; and the check made before the database is.

import (
	"bufio"
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/belune-hq/belune/internal/config"
	"github.com/belune-hq/belune/internal/netalias"
	"github.com/belune-hq/belune/internal/runtime"
	"github.com/belune-hq/belune/internal/service"
	"github.com/belune-hq/belune/internal/testutil"
)

// loadConfig loads with only env set, of everything that names an address.
func loadConfig(t *testing.T, env map[string]string) *config.Config {
	t.Helper()
	for _, name := range []string{
		netalias.DomainEnv, "DATABASE_URL", "REDIS_URL", "CADDY_ADMIN_URL", "CADDY_TLS_PROBE_ADDR",
		"DASHBOARD_UPSTREAM", "BUILDKIT_HOST", "OTEL_EXPORTER_OTLP_ENDPOINT", "SMTP_HOST",
		"BACKUP_S3_ENDPOINT", "PUBLIC_BASE_URL", "WEBHOOK_PUBLIC_URL",
		"DOCKER_HOST", "HTTP_PROXY", "HTTPS_PROXY", "http_proxy", "https_proxy",
	} {
		t.Setenv(name, "") // restores the value afterwards
		require.NoError(t, os.Unsetenv(name))
	}
	t.Setenv("BACKUP_REMOTE_CONFIG_PATH", t.TempDir()+"/none")
	t.Setenv("JWT_SECRET", strings.Repeat("x", 32))
	t.Setenv("ENCRYPTION_KEY", testutil.TestEncryptionKey)
	for name, value := range env {
		t.Setenv(name, value)
	}
	cfg, err := config.Load()
	require.NoError(t, err)
	return cfg
}

// exampleEnv are the addresses install.sh writes, as .env.example shows them.
func exampleEnv(t *testing.T) map[string]string {
	t.Helper()
	file, err := os.Open("../../../../.env.example")
	require.NoError(t, err)
	defer func() { _ = file.Close() }()
	out := map[string]string{}
	for lines := bufio.NewScanner(file); lines.Scan(); {
		name, value, _ := strings.Cut(lines.Text(), "=")
		switch name {
		case "DATABASE_URL", "REDIS_URL", "CADDY_ADMIN_URL":
			out[name] = value
		}
	}
	require.Len(t, out, 3)
	return out
}

func reservedNames(t *testing.T, cfg *config.Config) []string {
	t.Helper()
	reserved, err := service.NewAliasPolicy(testQueries, testKeyring, cfg).Reserved(context.Background())
	require.NoError(t, err)
	return reserved
}

func TestReservedBundledNames(t *testing.T) {
	const domain = "belune.internal"

	t.Run("defaults under the platform domain", func(t *testing.T) {
		reserved := reservedNames(t, loadConfig(t, map[string]string{netalias.DomainEnv: domain}))
		for _, name := range netalias.Bundled {
			assert.NotContains(t, reserved, name)
		}
	})
	t.Run("a stock .env under the platform domain", func(t *testing.T) {
		env := exampleEnv(t)
		env[netalias.DomainEnv] = domain
		env["BUILDKIT_HOST"] = "tcp://buildkit:1234"
		env["CADDY_ADMIN_URL"] = "http://caddy:2019"
		env["SMTP_HOST"] = "redis" // a bare host, not a URL
		cfg := loadConfig(t, env)
		assert.Equal(t, "redis."+domain, cfg.SMTPHost)
		reserved := reservedNames(t, cfg)
		for _, name := range netalias.Bundled {
			assert.NotContains(t, reserved, name)
		}
		assert.ElementsMatch(t, []string{"postgres", "redis", "caddy", "belune", "buildkit"}, cfg.QualifiedHosts)
	})
	t.Run("a stock .env without it", func(t *testing.T) {
		env := exampleEnv(t)
		cfg := loadConfig(t, env)
		assert.Equal(t, env["DATABASE_URL"], cfg.DatabaseURL)
		assert.Equal(t, env["REDIS_URL"], cfg.RedisURL)
		assert.Empty(t, cfg.QualifiedHosts)
		reserved := reservedNames(t, cfg)
		for _, name := range []string{"postgres", "redis", "caddy", "belune", "crowdsec"} {
			assert.Contains(t, reserved, name)
		}
	})
	for _, set := range []string{"", domain} {
		t.Run("a custom database, domain "+set, func(t *testing.T) {
			for _, url := range []string{"postgres://u:p@db:5432/x", "postgres://u:p@postgres.example.com:5432/x"} {
				cfg := loadConfig(t, map[string]string{netalias.DomainEnv: set, "DATABASE_URL": url})
				assert.Equal(t, url, cfg.DatabaseURL)
			}
			cfg := loadConfig(t, map[string]string{netalias.DomainEnv: set, "DATABASE_URL": "postgres://u:p@db:5432/x"})
			assert.Contains(t, reservedNames(t, cfg), "db")
		})
	}
}

func TestCheckPlatformNames(t *testing.T) {
	ctx := context.Background()
	project := runtime.NetworkInfo{Name: "belune-shop", Labels: map[string]string{"managed-by": "belune"}}
	// The dev stack's own network: same prefix, not a project's.
	devNetwork := runtime.NetworkInfo{Name: "belune-infra"}
	bare := &config.Config{DatabaseURL: "postgres://u:secret@postgres:5432/belune"}

	held := &testutil.MockContainerRuntime{
		ListNetworks_: []runtime.NetworkInfo{project},
		AliasHolders:  map[string][]string{"postgres": {"web-1"}},
	}
	err := service.CheckPlatformNames(ctx, bare, held)
	require.Error(t, err)
	for _, part := range []string{`"postgres"`, "web-1", "belune-shop"} {
		assert.Contains(t, err.Error(), part)
	}
	assert.NotContains(t, err.Error(), "secret")

	free := &testutil.MockContainerRuntime{ListNetworks_: []runtime.NetworkInfo{project}}
	assert.NoError(t, service.CheckPlatformNames(ctx, bare, free))

	held.ListNetworks_ = []runtime.NetworkInfo{devNetwork}
	assert.NoError(t, service.CheckPlatformNames(ctx, bare, held))

	held.ListNetworks_ = []runtime.NetworkInfo{project}
	dotted := &config.Config{DatabaseURL: "postgres://u:p@postgres.belune.internal:5432/belune", PlatformDomain: "belune.internal"}
	assert.NoError(t, service.CheckPlatformNames(ctx, dotted, held))

	assert.NoError(t, service.CheckPlatformNames(ctx, bare, unreachableDocker{}), "Docker is not a startup dependency")
}

type unreachableDocker struct{ runtime.ContainerRuntime }

func (unreachableDocker) ListNetworks(context.Context) ([]runtime.NetworkInfo, error) {
	return nil, errors.New("cannot connect to the Docker daemon")
}
