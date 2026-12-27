package app

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/belune-hq/belune/internal/config"
	"github.com/belune-hq/belune/internal/runtime"
	"github.com/belune-hq/belune/internal/testutil"
)

// The check must come before the connection: that first connection is what would
// reach the app holding the name.
func TestConnectDatabaseChecksPlatformNamesFirst(t *testing.T) {
	rt := &testutil.MockContainerRuntime{
		ListNetworks_: []runtime.NetworkInfo{{Name: "belune-shop", Labels: map[string]string{"managed-by": "belune"}}},
		AliasHolders:  map[string][]string{"zzdb": {"web-1"}},
	}
	// zzdb does not resolve, so dialing it would fail with a different error.
	_, err := connectDatabase(&config.Config{DatabaseURL: "postgres://u:p@zzdb:5432/x?connect_timeout=2"}, rt)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "refusing to start")
}
