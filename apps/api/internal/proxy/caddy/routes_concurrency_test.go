package caddy

import (
	"context"
	"fmt"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/belune-hq/belune/internal/proxy"
)

// Adding a domain commits its row and then pushes the route, so a reconcile pass
// that lands in between pushes the same host at the same moment. Each push is
// remove → append → read-and-rewrite the whole array; two of them interleaved
// append the same @id twice, or one rewrites the array from a stale read, and
// Caddy refuses the config. The domain request then answered 500 — the smoke
// drill saw it twice (2026-11-02, 2026-12-25) before this was serialised.
//
// Run against a throwaway Caddy (see TestRealCaddy_RestartedCaddyDoesNotShadowDomains).
func TestRealCaddy_ConcurrentWritesForOneHostAllSucceed(t *testing.T) {
	c := liveClient(t)
	ctx := context.Background()

	hosts := []string{"race-a.belune.local", "race-b.belune.local", "race-c.belune.local"}
	t.Cleanup(func() {
		for _, h := range hosts {
			_ = c.RemoveRoute(ctx, h, "/")
		}
	})

	const rounds = 8
	var wg sync.WaitGroup
	errs := make(chan error, rounds*len(hosts)*3)
	for i := 0; i < rounds; i++ {
		for _, h := range hosts {
			cfg := proxy.RouteConfig{Hostname: h, Upstreams: []string{"http://127.0.0.1:9"}}
			// The handler's push, the reconciler's ensure, and a second handler
			// (another domain edit) — all for the same host at once.
			wg.Add(3)
			go func() { defer wg.Done(); errs <- c.AddRoute(ctx, cfg) }()
			go func() { defer wg.Done(); _, err := c.EnsureRoute(ctx, cfg); errs <- err }()
			go func() { defer wg.Done(); errs <- c.AddRoute(ctx, cfg) }()
		}
	}
	wg.Wait()
	close(errs)
	var failed []string
	for err := range errs {
		if err != nil {
			failed = append(failed, err.Error())
		}
	}
	assert.Empty(t, failed, "every concurrent push must succeed")

	// And exactly one route per host survives, ahead of the catch-all.
	raw, err := c.fetchRawRoutes(ctx)
	require.NoError(t, err)
	ids := idsOf(t, raw)
	for _, h := range hosts {
		n := 0
		for _, id := range ids {
			if id == routeIDFor(h, "/") {
				n++
			}
		}
		assert.Equal(t, 1, n, fmt.Sprintf("%s: one route, got ids %v", h, ids))
	}
	require.NotEmpty(t, ids)
	assert.Equal(t, catchAllRouteID, ids[len(ids)-1], "the catch-all stays last")
}
