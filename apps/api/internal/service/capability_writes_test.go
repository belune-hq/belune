package service_test

// The capability writers, called directly. Each is proven to write, to refuse with a
// typed error while writing nothing, and to leave nothing behind when the caller's
// transaction rolls back -- the property the compose importer relies on.

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/belune-hq/belune/internal/appports"
	"github.com/belune-hq/belune/internal/portproxy"
	"github.com/belune-hq/belune/internal/runtime"
	"github.com/belune-hq/belune/internal/runtimesettings"
	"github.com/belune-hq/belune/internal/service"
	"github.com/belune-hq/belune/internal/store"
	"github.com/belune-hq/belune/internal/store/generated"
	"github.com/belune-hq/belune/internal/testutil"
)

func ptr[T any](v T) *T { return &v }

type writeFixture struct {
	svc     *service.ApplicationService
	project generated.Project
	app     generated.Application
}

func newWriteFixture(t *testing.T) writeFixture {
	t.Helper()
	t.Cleanup(func() { truncate(t) })
	_, project := seedUserAndProject(t)
	svc := service.NewApplicationService(testPool, testQueries,
		runtime.NewLocalRuntimes(&testutil.MockContainerRuntime{}), testKeyring, t.TempDir(), nil)
	f := writeFixture{svc: svc, project: project}
	f.app = f.newApp(t, "app")
	return f
}

func (f writeFixture) newApp(t *testing.T, name string) generated.Application {
	t.Helper()
	app, err := f.svc.Create(context.Background(), service.CreateApplicationParams{
		ProjectID: f.project.ID, ProjectSlug: f.project.Slug, Name: name, BaseSlug: name,
		Type: "image", SourceImage: "nginx:alpine", BuildType: "image",
	})
	require.NoError(t, err)
	return app
}

func (f writeFixture) reload(t *testing.T) generated.Application {
	t.Helper()
	got, err := testQueries.GetApplication(context.Background(), f.app.ID)
	require.NoError(t, err)
	return got
}

var errRollback = errors.New("roll it back")

// rolledBack runs fn in a transaction that always rolls back.
func rolledBack(t *testing.T, fn func(q *generated.Queries)) {
	t.Helper()
	err := store.WithTx(context.Background(), testPool, func(q *generated.Queries) error {
		fn(q)
		return errRollback
	})
	require.ErrorIs(t, err, errRollback)
}

func requireRefusal(t *testing.T, err error, status int, message string) {
	t.Helper()
	var refusal *service.RefusalError
	require.ErrorAs(t, err, &refusal)
	assert.Equal(t, status, refusal.Status)
	assert.Contains(t, refusal.Message, message)
}

func TestSetPrivileges(t *testing.T) {
	f := newWriteFixture(t)
	ctx := context.Background()

	rolledBack(t, func(q *generated.Queries) {
		_, _, err := f.svc.SetPrivileges(ctx, q, f.app.ID, []string{"NET_ADMIN"}, []string{})
		require.NoError(t, err)
	})
	assert.Empty(t, f.reload(t).AdditionalCapabilities, "a rolled-back write must leave nothing")

	_, _, err := f.svc.SetPrivileges(ctx, testQueries, f.app.ID, []string{"SYS_ADMIN"}, []string{})
	requireRefusal(t, err, http.StatusBadRequest, "SYS_ADMIN")
	assert.Empty(t, f.reload(t).AdditionalCapabilities)

	_, _, err = f.svc.SetPrivileges(ctx, testQueries, pgtype.UUID{Valid: true}, []string{}, []string{})
	requireRefusal(t, err, http.StatusNotFound, "application not found")

	_, _, err = f.svc.SetPrivileges(ctx, testQueries, f.app.ID, []string{"NET_ADMIN"}, []string{})
	require.NoError(t, err)
	assert.Equal(t, []string{"NET_ADMIN"}, f.reload(t).AdditionalCapabilities)
}

func TestCreateHostMount(t *testing.T) {
	f := newWriteFixture(t)
	ctx := context.Background()
	mounts := func() []generated.ApplicationHostMount {
		rows, err := testQueries.ListApplicationHostMounts(ctx, f.app.ID)
		require.NoError(t, err)
		return rows
	}
	in := service.HostMountInput{HostPath: "/srv/media", MountPath: "/media", BeluneDir: "/opt/belune"}

	rolledBack(t, func(q *generated.Queries) {
		_, err := f.svc.CreateHostMount(ctx, q, f.app.ID, in)
		require.NoError(t, err)
	})
	assert.Empty(t, mounts())

	bad := in
	bad.HostPath = "/opt/belune/data"
	_, err := f.svc.CreateHostMount(ctx, testQueries, f.app.ID, bad)
	requireRefusal(t, err, http.StatusBadRequest, "/opt/belune")
	assert.Empty(t, mounts())

	m, err := f.svc.CreateHostMount(ctx, testQueries, f.app.ID, in)
	require.NoError(t, err)
	assert.True(t, m.ReadOnly, "read-only when the caller says nothing")
	_, err = f.svc.CreateHostMount(ctx, testQueries, f.app.ID, in)
	requireRefusal(t, err, http.StatusConflict, "already used")
	assert.Len(t, mounts(), 1)

	rolledBack(t, func(q *generated.Queries) {
		_, err := f.svc.DeleteHostMount(ctx, q, f.app.ID, m.ID)
		require.NoError(t, err)
	})
	assert.Len(t, mounts(), 1)
	_, err = f.svc.DeleteHostMount(ctx, testQueries, f.newApp(t, "other").ID, m.ID)
	requireRefusal(t, err, http.StatusNotFound, "host mount not found")
	_, err = f.svc.DeleteHostMount(ctx, testQueries, f.app.ID, m.ID)
	require.NoError(t, err)
	assert.Empty(t, mounts())
}

func TestSetRuntimeSettings(t *testing.T) {
	f := newWriteFixture(t)
	ctx := context.Background()
	stored := func() string { return string(f.reload(t).RuntimeSettings) }
	before := stored()

	rolledBack(t, func(q *generated.Queries) {
		_, err := f.svc.SetRuntimeSettings(ctx, q, f.app.ID, runtimesettings.Settings{User: "1000"})
		require.NoError(t, err)
	})
	assert.JSONEq(t, before, stored())

	_, err := f.svc.SetRuntimeSettings(ctx, testQueries, f.app.ID, runtimesettings.Settings{StopGraceSeconds: ptr(9999)})
	requireRefusal(t, err, http.StatusBadRequest, "stop")
	assert.JSONEq(t, before, stored())

	doc, err := f.svc.SetRuntimeSettings(ctx, testQueries, f.app.ID, runtimesettings.Settings{User: "1000"})
	require.NoError(t, err)
	assert.JSONEq(t, string(doc), stored())
	assert.Contains(t, stored(), "1000")
}

func TestSetPorts(t *testing.T) {
	f := newWriteFixture(t)
	ctx := context.Background()
	queue := &testutil.MockTaskEnqueuer{}
	f.svc.SetTaskEnqueuer(queue)
	stored := func() []generated.ApplicationPort {
		rows, err := testQueries.ListApplicationPorts(ctx, f.app.ID)
		require.NoError(t, err)
		return rows
	}
	list := []appports.Port{{Protocol: "tcp", HostPort: 25565, ContainerPort: 25565, Access: "local"}}

	rolledBack(t, func(q *generated.Queries) {
		_, rows, err := f.svc.SetPorts(ctx, q, f.app.ID, list, service.PortsOptions{})
		require.NoError(t, err)
		require.Len(t, rows, 1)
	})
	assert.Empty(t, stored())
	assert.Empty(t, queue.Tasks, "SetPorts must not queue anything: the transaction may still roll back")

	err := store.WithTx(ctx, testPool, func(q *generated.Queries) error {
		_, _, err := f.svc.SetPorts(ctx, q, f.app.ID,
			[]appports.Port{{Protocol: "tcp", HostPort: 22, ContainerPort: 22, Access: "local"}}, service.PortsOptions{})
		return err
	})
	requireRefusal(t, err, http.StatusBadRequest, "22")
	assert.Empty(t, stored())

	require.NoError(t, store.WithTx(ctx, testPool, func(q *generated.Queries) error {
		_, _, err := f.svc.SetPorts(ctx, q, f.app.ID, list, service.PortsOptions{})
		return err
	}))
	assert.Len(t, stored(), 1)
	assert.Empty(t, queue.Tasks)
	f.svc.SyncPortProxy(f.app.ID)
	require.Len(t, queue.Tasks, 1)
	assert.Equal(t, portproxy.TaskReconcile, queue.Tasks[0].TypeName)
}

func TestSetDependencies(t *testing.T) {
	f := newWriteFixture(t)
	ctx := context.Background()
	other := f.newApp(t, "other")
	stored := func() int {
		rows, err := testQueries.ListApplicationDependencies(ctx, f.app.ID)
		require.NoError(t, err)
		return len(rows)
	}
	on := func(id pgtype.UUID) service.DependenciesInput {
		return service.DependenciesInput{TimeoutSeconds: ptr(60), Targets: []service.DependencyTarget{{Kind: "application", TargetID: id.String()}}}
	}
	set := func(app pgtype.UUID, in service.DependenciesInput) error {
		return store.WithTx(ctx, testPool, func(q *generated.Queries) error {
			_, err := f.svc.SetDependencies(ctx, q, app, in)
			return err
		})
	}

	rolledBack(t, func(q *generated.Queries) {
		_, err := f.svc.SetDependencies(ctx, q, f.app.ID, on(other.ID))
		require.NoError(t, err)
	})
	assert.Zero(t, stored())
	assert.False(t, f.reload(t).DependencyTimeoutSeconds.Valid)

	require.NoError(t, set(f.app.ID, on(other.ID)))
	assert.Equal(t, 1, stored())

	requireRefusal(t, set(other.ID, on(f.app.ID)), http.StatusBadRequest, "dependency cycle: other → app → other")
	rows, err := testQueries.ListApplicationDependencies(ctx, other.ID)
	require.NoError(t, err)
	assert.Empty(t, rows)
}

func TestSetNetworkParent(t *testing.T) {
	f := newWriteFixture(t)
	ctx := context.Background()
	parent := f.newApp(t, "parent")

	rolledBack(t, func(q *generated.Queries) {
		_, err := f.svc.SetNetworkParent(ctx, q, f.app.ID, parent.ID)
		require.NoError(t, err)
	})
	assert.False(t, f.reload(t).NetworkParentID.Valid)

	_, err := f.svc.SetNetworkParent(ctx, testQueries, f.app.ID, f.app.ID)
	requireRefusal(t, err, http.StatusBadRequest, "its own network")
	assert.False(t, f.reload(t).NetworkParentID.Valid)

	name, err := f.svc.SetNetworkParent(ctx, testQueries, f.app.ID, parent.ID)
	require.NoError(t, err)
	assert.Equal(t, "parent", name)
	assert.Equal(t, parent.ID, f.reload(t).NetworkParentID)
}

func TestSetRunMode(t *testing.T) {
	f := newWriteFixture(t)
	ctx := context.Background()
	set := func(mode string) error {
		return store.WithTx(ctx, testPool, func(q *generated.Queries) error {
			_, err := f.svc.SetRunMode(ctx, q, f.app.ID, mode, nil)
			return err
		})
	}

	rolledBack(t, func(q *generated.Queries) {
		timeout, err := f.svc.SetRunMode(ctx, q, f.app.ID, "job", nil)
		require.NoError(t, err)
		assert.Equal(t, 900, timeout)
	})
	assert.Equal(t, "service", f.reload(t).RunMode)

	requireRefusal(t, set("daemon"), http.StatusBadRequest, `run_mode must be`)
	assert.Equal(t, "service", f.reload(t).RunMode)

	require.NoError(t, set("job"))
	assert.Equal(t, "job", f.reload(t).RunMode)
}

// The importer's shape: applications created and then configured inside ONE
// transaction. Every writer must read through the q it is given, or it cannot see
// the rows that are not committed yet.
func TestCapabilityWriters_WorkOnRowsOfTheCallersTransaction(t *testing.T) {
	f := newWriteFixture(t)
	ctx := context.Background()

	rolledBack(t, func(q *generated.Queries) {
		newApp := func(name string) pgtype.UUID {
			app, err := q.CreateApplication(ctx, generated.CreateApplicationParams{
				ProjectID: f.project.ID, Name: name, Slug: name, Type: "image", BuildType: "image",
			})
			require.NoError(t, err)
			return app.ID
		}
		web, db, sidecar, job := newApp("web"), newApp("db"), newApp("sidecar"), newApp("job")

		_, err := f.svc.CreateHostMount(ctx, q, web, service.HostMountInput{HostPath: "/srv/a", MountPath: "/a", BeluneDir: "/opt/belune"})
		require.NoError(t, err)
		_, _, err = f.svc.SetPorts(ctx, q, web, []appports.Port{{Protocol: "tcp", HostPort: 25566, ContainerPort: 25566, Access: "local"}}, service.PortsOptions{})
		require.NoError(t, err)
		_, err = f.svc.SetRuntimeSettings(ctx, q, web, runtimesettings.Settings{User: "1000"})
		require.NoError(t, err)
		_, _, err = f.svc.SetPrivileges(ctx, q, web, []string{"NET_ADMIN"}, []string{})
		require.NoError(t, err)
		_, err = f.svc.SetRunMode(ctx, q, job, "job", nil)
		require.NoError(t, err)
		_, err = f.svc.SetNetworkParent(ctx, q, sidecar, web)
		require.NoError(t, err)
		saved, err := f.svc.SetDependencies(ctx, q, web, service.DependenciesInput{Targets: []service.DependencyTarget{
			{Kind: "application", TargetID: db.String()}, {Kind: "application", TargetID: job.String()},
		}})
		require.NoError(t, err)
		assert.Equal(t, "completed", saved.Dependencies[1].Condition, "it sees the run mode set just before")

		// The network parent is an implicit dependency, set in this same transaction.
		_, err = f.svc.SetDependencies(ctx, q, web, service.DependenciesInput{Targets: []service.DependencyTarget{
			{Kind: "application", TargetID: sidecar.String()},
		}})
		requireRefusal(t, err, http.StatusBadRequest, "dependency cycle")
	})
}
