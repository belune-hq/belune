package handler_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/belune-hq/belune/internal/template"
	"github.com/belune-hq/belune/internal/testutil"
)

// Templates write their dependencies through the same service method as the API, so
// every shipped one must pass its checks.
func TestDependencies_EveryShippedTemplateIsAccepted(t *testing.T) {
	catalog, err := template.Default()
	require.NoError(t, err)
	for _, m := range catalog.List() {
		want := 0
		for _, svc := range m.Services {
			want += len(svc.DependsOn)
		}
		if want == 0 {
			continue
		}
		t.Run(m.ID, func(t *testing.T) {
			resetDB(t)
			t.Cleanup(func() { env.Asynq.Tasks = nil })
			admin := env.SetupAdmin(t, "tpl@test.com", "password123")
			inputs := map[string]string{}
			for _, in := range m.Inputs {
				inputs[in.Key] = "someone@example.com"
			}
			resp := env.DoRequest(t, "POST", "/api/templates/"+m.ID+"/instantiate",
				map[string]any{"new_project_name": "P", "inputs": inputs, "hostname": "app.example.com"}, testutil.AuthHeader(admin))
			body := readJSONClose(t, resp)
			require.Equal(t, http.StatusAccepted, resp.StatusCode, "%v", body)
			var n int
			require.NoError(t, env.Pool.QueryRow(context.Background(), `SELECT count(*) FROM application_dependencies`).Scan(&n))
			assert.Equal(t, want, n)
		})
	}
}
