package service_test

// The creation writers the Compose import runs in one transaction: each writes
// through q, so a rollback leaves nothing.

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/belune-hq/belune/internal/config"
	"github.com/belune-hq/belune/internal/runtime"
	"github.com/belune-hq/belune/internal/service"
	"github.com/belune-hq/belune/internal/store/generated"
	"github.com/belune-hq/belune/internal/testutil"
)

func countRows(t *testing.T, table string) int {
	t.Helper()
	var n int
	require.NoError(t, testPool.QueryRow(context.Background(), "SELECT count(*) FROM "+table).Scan(&n))
	return n
}

func TestCreationWritesRollBack(t *testing.T) {
	ctx := context.Background()
	f := newWriteFixture(t)
	rt := &testutil.MockContainerRuntime{ListVolumes_: []runtime.VolumeInfo{{Name: "compose_data"}}}
	runtimes := runtime.NewLocalRuntimes(rt)
	apps := service.NewApplicationService(testPool, testQueries, runtimes, testKeyring, t.TempDir(), nil)
	dbs := service.NewDatabaseService(testPool, testQueries, runtimes, nil, nil)
	dbs.SetKeyring(testKeyring)
	policy := service.NewAliasPolicy(testQueries, testKeyring, &config.Config{})
	apps.SetAliasPolicy(policy)
	dbs.SetAliasPolicy(policy)

	tables := []string{
		"projects", "applications", "application_instances", "application_process_types", "databases",
		"env_vars", "application_file_mounts", "application_volumes", "adopted_volumes", "domains", "project_network_aliases",
	}
	counts := func() map[string]int {
		out := map[string]int{}
		for _, table := range tables {
			out[table] = countRows(t, table)
		}
		return out
	}
	before := counts()

	// Everything hangs off a project and an application that exist only in q.
	rolledBack(t, func(q *generated.Queries) {
		project, err := service.CreateProjectWithUniqueSlug(ctx, q, "Imported", f.project.Slug, f.project.UserID, f.project.ServerID)
		require.NoError(t, err)
		assert.NotEqual(t, f.project.Slug, project.Slug, "a taken slug is suffixed, inside the transaction")

		app, err := apps.CreateTx(ctx, q, service.CreateApplicationParams{
			ProjectID: project.ID, ProjectSlug: project.Slug, Name: "web", BaseSlug: "web",
			Type: "image", SourceImage: "nginx:alpine", BuildType: "image",
		})
		require.NoError(t, err)

		db, creds, err := dbs.CreateRecord(ctx, q, project, service.DatabaseRecordParams{Name: "db", Type: "postgres", Version: "16"})
		require.NoError(t, err)
		assert.NotEmpty(t, creds["password"])
		assert.Contains(t, db.Slug, project.Slug+"-db-")

		require.NoError(t, apps.UpsertEnvVar(ctx, q, app.ID, "K", "v", true))
		_, err = apps.CreateFileMount(ctx, q, app.ID, service.FileMountInput{MountPath: "/etc/x.conf", Content: "x"})
		require.NoError(t, err)
		_, err = apps.CreateVolume(ctx, q, app.ID, "cache", "/cache")
		require.NoError(t, err)
		_, err = apps.AdoptVolumeTx(ctx, q, generated.CreateApplicationVolumeParams{
			ApplicationID: app.ID, Name: "data", MountPath: "/data", ExternalName: pgtype.Text{String: "compose_data", Valid: true},
		})
		require.NoError(t, err)

		types, err := q.ListProcessTypesByApplication(ctx, app.ID)
		require.NoError(t, err)
		require.Len(t, types, 1)
		entry, args := []string{}, []string{"serve"}
		pt, _, err := apps.UpdateProcessTypeTx(ctx, q, app.ID, types[0].ID, service.ProcessTypePatch{ExecEntrypoint: &entry, ExecArgs: &args})
		require.NoError(t, err)
		assert.Equal(t, args, pt.ExecArgs)
		_, _, err = apps.CreateProcessTypeTx(ctx, q, app.ID, service.ProcessTypeInput{Name: "worker", Command: "work"})
		require.NoError(t, err)

		_, err = service.CreateDomainRow(ctx, q, app, generated.CreateDomainParams{
			ApplicationID: app.ID, Hostname: "x.example.com", SslMode: "off", Path: "/",
		})
		require.NoError(t, err)
		require.NoError(t, apps.SetNetworkAlias(ctx, q, app.ID, "web"))
		require.NoError(t, dbs.SetNetworkAlias(ctx, q, db.ID, "db"))
		require.NoError(t, service.StampSource(ctx, q, "application", app.ID, "compose-import", "p@sha256:abc"))
		require.NoError(t, service.StampSource(ctx, q, "database", db.ID, "compose-import", "p@sha256:abc"))
		got, err := q.GetDatabase(ctx, db.ID)
		require.NoError(t, err)
		assert.Equal(t, "compose-import", got.SourceKind.String)
	})

	assert.Equal(t, before, counts(), "a rolled-back write must leave nothing")
}
