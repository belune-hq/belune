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

// The stamp is best-effort, so a broken statement only ever showed as a log line.
func TestTemplate_StampsItsDatabases(t *testing.T) {
	catalog, err := template.Default()
	require.NoError(t, err)
	for _, m := range catalog.List() {
		if len(m.Databases) == 0 {
			continue
		}
		resetDB(t)
		t.Cleanup(func() { env.Asynq.Tasks = nil })
		admin := env.SetupAdmin(t, "tpl-source@test.com", "password123")
		inputs := map[string]string{}
		for _, in := range m.Inputs {
			inputs[in.Key] = "someone@example.com"
		}
		resp := env.DoRequest(t, "POST", "/api/templates/"+m.ID+"/instantiate",
			map[string]any{"new_project_name": "P", "inputs": inputs, "hostname": "app.example.com"}, testutil.AuthHeader(admin))
		body := readJSONClose(t, resp)
		require.Equal(t, http.StatusAccepted, resp.StatusCode, "%v", body)

		var unstamped int
		require.NoError(t, env.Pool.QueryRow(context.Background(),
			`SELECT count(*) FROM databases WHERE source_kind IS DISTINCT FROM 'template'`).Scan(&unstamped))
		assert.Zero(t, unstamped, m.ID)
		return
	}
	t.Skip("no shipped template has a database")
}
