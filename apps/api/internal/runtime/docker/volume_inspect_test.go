package docker

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/docker/docker/client"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A crafted name must never reach another Docker API endpoint.
func TestInspectVolumeStaysUnderVolumes(t *testing.T) {
	var paths []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"Name":"data"}`))
	}))
	t.Cleanup(server.Close)
	cli, err := client.NewClientWithOpts(client.WithHost("tcp://"+strings.TrimPrefix(server.URL, "http://")), client.WithVersion("1.48"))
	require.NoError(t, err)
	c := &Client{cli: cli}

	v, err := c.InspectVolume(context.Background(), "data")
	require.NoError(t, err)
	require.NotNil(t, v)

	for _, name := range []string{"../version", "x/../../version", "../../v1.48/info", "a/b", "..", ""} {
		_, err := c.InspectVolume(context.Background(), name)
		assert.Error(t, err, name)
	}
	assert.Equal(t, []string{"/v1.48/volumes/data"}, paths)
}
