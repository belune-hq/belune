package service_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/belune-hq/belune/internal/composeimport"
	"github.com/belune-hq/belune/internal/runtime"
	"github.com/belune-hq/belune/internal/service"
	"github.com/belune-hq/belune/internal/store/generated"
	"github.com/belune-hq/belune/internal/testutil"
)

// The planner refuses a member every admin grant. The writer does not rely on it:
// here it is handed an admin's plan under a member's role.
func TestImportComposeRefusesAMemberTheAdminGrants(t *testing.T) {
	ctx := context.Background()
	f := newWriteFixture(t)
	runtimes := runtime.NewLocalRuntimes(&testutil.MockContainerRuntime{})
	apps := service.NewApplicationService(testPool, testQueries, runtimes, testKeyring, t.TempDir(), nil)
	dbs := service.NewDatabaseService(testPool, testQueries, runtimes, nil, nil)
	dbs.SetKeyring(testKeyring)

	for name, grant := range map[string]string{
		"host mount": `volumes: ["/srv/a:/a"]`,
		"port":       `ports: ["5432:5432", "6379:6379"]`,
		"capability": `cap_add: [NET_ADMIN]`,
		"device":     `devices: ["/dev/net/tun:/dev/net/tun"]`,
		"adopted":    "volumes: [data:/d]\nvolumes:\n  data: {name: existing-data}",
	} {
		t.Run(name, func(t *testing.T) {
			in := composeimport.Input{Compose: "services:\n  x:\n    image: a/b:1\n    " + grant + "\n", BeluneDir: "/opt/belune"}
			project, err := composeimport.Load(ctx, in)
			require.NoError(t, err)
			choices := map[string]string{}
			switch name {
			case "capability":
				choices["services.x.cap_add[0]"] = "grant"
			case "device":
				choices["services.x.devices[0]"] = "grant"
			}
			facts := composeimport.Facts{ExistingVolumes: map[string]composeimport.VolumeFact{"existing-data": {Exists: true}}}
			plan, err := composeimport.BuildPlan(project, in, "admin", facts, choices)
			require.NoError(t, err)
			require.True(t, service.ImportNeedsAdmin(plan))

			before := countRows(t, "applications")
			rolledBack(t, func(q *generated.Queries) {
				_, err := apps.ImportCompose(ctx, q, dbs, service.ComposeImportParams{
					Plan: plan, ProjectID: f.project.ID, UserID: f.project.UserID, Role: "member", BeluneDir: "/opt/belune",
				})
				requireRefusal(t, err, http.StatusForbidden, "administrator")
			})
			assert.Equal(t, before, countRows(t, "applications"))
		})
	}
}
