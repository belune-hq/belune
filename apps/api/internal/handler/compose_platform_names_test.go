package handler_test

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/belune-hq/belune/internal/netalias"
)

// With the bundled services dialed by dotted names, a Compose file keeps its
// `postgres` and `redis`; without, both stay Belune's and are renamed.
func TestComposeApply_BundledServiceNames(t *testing.T) {
	const stack = `
services:
  postgres:
    image: postgres:16
    environment: {POSTGRES_PASSWORD: x}
  redis:
    image: redis:7
`
	aliases := func(t *testing.T, domain string) []string {
		f := newApplyFixture(t)
		resetAliasMock(t)
		saved := *env.Config
		t.Cleanup(func() { *env.Config = saved })
		q := netalias.NewQualifier(domain)
		env.Config.PlatformDomain = q.Domain
		env.Config.DatabaseURL = q.Postgres("postgres://u:p@postgres:5432/belune")
		env.Config.RedisURL = q.Address("redis://redis:6379")
		t.Setenv(netalias.DomainEnv, domain)
		t.Setenv("BUILDKIT_HOST", "tcp://buildkit:1234")

		req := map[string]any{"compose": stack, "project_name": "Names"}
		code, out := applyCompose(t, f.member, applyBody(t, f.member, req, nil))
		require.Equal(t, http.StatusCreated, code, "%v", out)
		return queryStrings(t, `SELECT alias FROM project_network_aliases WHERE project_id=$1 ORDER BY alias`, out["project_id"].(string))
	}

	t.Run("with the platform domain", func(t *testing.T) {
		assert.Equal(t, []string{"postgres", "redis"}, aliases(t, "belune.internal"))
	})
	t.Run("without it", func(t *testing.T) {
		got := aliases(t, "")
		assert.NotContains(t, got, "postgres")
		assert.NotContains(t, got, "redis")
	})
}
