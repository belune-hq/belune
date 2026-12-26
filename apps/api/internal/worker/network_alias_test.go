package worker_test

import (
	"context"
	"errors"
	"testing"

	"github.com/hibiken/asynq"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/belune-hq/belune/internal/store/generated"
	"github.com/belune-hq/belune/internal/testutil"
)

// deployWithAlias deploys an app holding alias and returns what Docker was asked
// to create.
func deployWithAlias(t *testing.T, rt *testutil.MockContainerRuntime, alias string) (generated.Application, []string) {
	t.Helper()
	ctx := context.Background()
	app, dep := seedApp(t)
	require.NoError(t, testQueries.SetApplicationNetworkAlias(ctx, generated.SetApplicationNetworkAliasParams{
		ProjectID: app.ProjectID, Alias: alias, ApplicationID: app.ID,
	}))
	h := newTestHandler(rt, &testutil.MockProxyManager{})
	h.Config.CaddyContainerName, h.Config.APIContainerName = "caddy-c", "api-c"
	require.NoError(t, h.HandleDeployTask(ctx, asynq.NewTask("deploy", mustMarshalPayload(t, app.ID, dep.ID))))
	require.Len(t, rt.CreateCalls, 1)
	return app, rt.CreateCalls[0].NetworkAliases
}

func TestDeploy_AppliesTheNetworkAlias(t *testing.T) {
	rt := &testutil.MockContainerRuntime{}
	app, aliases := deployWithAlias(t, rt, "api")
	assert.Equal(t, []string{app.Slug, "api"}, aliases)
	assert.Contains(t, rt.NetworkAttachCalls, "api-c belune-"+app.Slug[:len(app.Slug)-len("-app")])
}

// Never applied where the platform containers cannot be kept ahead of it.
func TestDeploy_WithholdsTheNetworkAlias(t *testing.T) {
	for name, rt := range map[string]*testutil.MockContainerRuntime{
		"old Docker":      {DaemonAPIVersion_: "1.47"},
		"cannot reattach": {ConnectNetworkErr: errors.New("boom")},
	} {
		t.Run(name, func(t *testing.T) {
			app, aliases := deployWithAlias(t, rt, "api")
			assert.Equal(t, []string{app.Slug}, aliases)
		})
	}
}

// An empty stored entrypoint reaches Docker as empty, not as nil.
func TestDeploy_ExecForm(t *testing.T) {
	ctx := context.Background()
	app, dep := seedApp(t)
	_, err := testPool.Exec(ctx, `UPDATE application_process_types SET exec_entrypoint = '{}', exec_args = '{serve,--port,80}' WHERE application_id = $1`, app.ID)
	require.NoError(t, err)
	rt := &testutil.MockContainerRuntime{}
	require.NoError(t, newTestHandler(rt, &testutil.MockProxyManager{}).HandleDeployTask(ctx, asynq.NewTask("deploy", mustMarshalPayload(t, app.ID, dep.ID))))
	require.Len(t, rt.CreateCalls, 1)
	assert.Equal(t, []string{}, rt.CreateCalls[0].Entrypoint)
	assert.Equal(t, []string{"serve", "--port", "80"}, rt.CreateCalls[0].Cmd)
}

func TestProvisionDatabase_AppliesTheNetworkAlias(t *testing.T) {
	ctx := context.Background()
	db := seedDatabase(t)
	require.NoError(t, testQueries.SetDatabaseNetworkAlias(ctx, generated.SetDatabaseNetworkAliasParams{
		ProjectID: db.ProjectID, Alias: "db", DatabaseID: db.ID,
	}))
	rt := &testutil.MockContainerRuntime{}
	payload := []byte(`{"database_id":"` + dbIDStr(db) + `"}`)
	require.NoError(t, newTestHandler(rt, &testutil.MockProxyManager{}).HandleProvisionDBTask(ctx, asynq.NewTask("provision_db", payload)))
	require.Len(t, rt.CreateCalls, 1)
	assert.Equal(t, []string{"db"}, rt.CreateCalls[0].NetworkAliases)
}
