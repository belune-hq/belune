package netalias

import (
	"os"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

func TestQualifyAddress(t *testing.T) {
	for in, want := range map[string]string{
		"redis://redis:6379":                "redis://redis.belune.internal:6379",
		"rediss://:p%40ss@redis:6380/2?a=b": "rediss://:p%40ss@redis.belune.internal:6380/2?a=b",
		"redis://REDIS":                     "redis://redis.belune.internal",
		"http://caddy:2019":                 "http://caddy.belune.internal:2019",
		"http://crowdsec:8080/v1?x=y":       "http://crowdsec.belune.internal:8080/v1?x=y",
		"tcp://buildkit:1234":               "tcp://buildkit.belune.internal:1234",
		"caddy:443":                         "caddy.belune.internal:443",
		"belune:8080":                       "belune.belune.internal:8080",
		"Postgres.":                         "postgres.belune.internal",

		// Not a bundled service's bare name.
		"redis://redis.example.com:6379": "redis://redis.example.com:6379",
		"postgres.example.com:5432":      "postgres.example.com:5432",
		"mypostgres:5432":                "mypostgres:5432",
		"10.0.0.5:6379":                  "10.0.0.5:6379",
		"http://[::1]:2019":              "http://[::1]:2019",
		"db":                             "db",
		"unix:///run/caddy/admin.sock":   "unix:///run/caddy/admin.sock",
		"caddy.belune.internal:443":      "caddy.belune.internal:443",
		"git@redis:org/repo.git":         "git@redis:org/repo.git",
		"":                               "",
	} {
		assert.Equal(t, want, NewQualifier("belune.internal").Address(in), in)
		assert.Equal(t, in, NewQualifier("").Address(in), "without the domain: %s", in)
	}
}

func TestQualifyPostgres(t *testing.T) {
	const d = ".belune.internal"
	for in, want := range map[string]string{
		"postgres://belune:p%40ss@postgres:5432/belune?sslmode=disable": "postgres://belune:p%40ss@postgres" + d + ":5432/belune?sslmode=disable",
		"postgresql://postgres/redis":                                   "postgresql://postgres" + d + "/redis",
		"postgres://u:postgres@db:5432/x":                               "postgres://u:postgres@db:5432/x",
		"postgres://u@db:5432,postgres:5433/x":                          "postgres://u@db:5432,postgres" + d + ":5433/x",
		"postgres://postgres,redis/x":                                   "postgres://postgres" + d + ",redis" + d + "/x",
		"postgres:///x?sslmode=disable&host=postgres":                   "postgres:///x?sslmode=disable&host=postgres" + d,
		"postgres://u@[::1]:5432/x":                                     "postgres://u@[::1]:5432/x",

		"host=postgres port=5432 user=belune password=redis dbname=caddy sslmode=disable": "host='postgres" + d + "' port=5432 user=belune password=redis dbname=caddy sslmode=disable",
		"user=u  host = 'db,postgres' password='a host=redis \\' b' sslmode=disable":      "user=u  host = 'db,postgres" + d + "' password='a host=redis \\' b' sslmode=disable",
		"host=db,redis port=5432,5433 user=u sslmode=disable":                             "host='db,redis" + d + "' port=5432,5433 user=u sslmode=disable",
		"host=postgres.example.com user=u":                                                "host=postgres.example.com user=u",
	} {
		got := NewQualifier("belune.internal").Postgres(in)
		assert.Equal(t, want, got, in)
		assert.Equal(t, in, NewQualifier("").Postgres(in), "without the domain: %s", in)

		// The driver must read what was meant, and nothing but the hosts may differ.
		before, err := pgx.ParseConfig(in)
		require.NoError(t, err, in)
		after, err := pgx.ParseConfig(got)
		require.NoError(t, err, got)
		assert.Equal(t, before.Password, after.Password, in)
		assert.Equal(t, before.Database, after.Database, in)
		hosts := func(c *pgx.ConnConfig) []string {
			out := []string{c.Host}
			for _, fallback := range c.Fallbacks {
				out = append(out, fallback.Host)
			}
			return out
		}
		wantHosts := hosts(before)
		q := NewQualifier("belune.internal")
		for i := range wantHosts {
			wantHosts[i] = q.Host(wantHosts[i])
		}
		assert.Equal(t, wantHosts, hosts(after), in)
	}
}

// The files that ship the other half of the rewrite. An alias on the wrong
// service would send one service's traffic to another, so the structure is read.
func TestShippedFilesAnswerToTheQualifiedNames(t *testing.T) {
	read := func(path string) []byte {
		raw, err := os.ReadFile("../../../../" + path)
		require.NoError(t, err)
		return raw
	}
	var compose struct {
		Services map[string]struct {
			Environment yaml.Node
			Networks    yaml.Node
		}
	}
	require.NoError(t, yaml.Unmarshal(read("infra/docker-compose.prod.yml"), &compose))
	aliases := func(service, network string) []string {
		node := compose.Services[service].Networks
		var networks map[string]struct{ Aliases []string }
		require.NoError(t, node.Decode(&networks), "networks of %s", service)
		return networks[network].Aliases
	}
	for _, name := range Bundled {
		network := "default"
		if name == "buildkit" {
			network = "build"
		}
		assert.Equal(t, []string{name + ".belune.internal"}, aliases(name, network), "aliases of %s on %s", name, network)
	}
	node := compose.Services["belune"].Environment
	var env map[string]string
	require.NoError(t, node.Decode(&env))
	assert.Equal(t, "belune.internal", env[DomainEnv])
	assert.Equal(t, "tcp://buildkit.belune.internal:1234", env["BUILDKIT_HOST"])
	assert.Contains(t, string(read("infra/caddy/Caddyfile.template")), "{$BELUNE_DASHBOARD_UPSTREAM:belune.belune.internal:8080}")
}
