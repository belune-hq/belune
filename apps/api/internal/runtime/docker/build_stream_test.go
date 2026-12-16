package docker

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	dockerclient "github.com/docker/docker/client"
	"github.com/stretchr/testify/require"
)

// The daemon's /build endpoint answers 200 and reports a failed step inside the
// stream. These cases are the shapes it actually sends; the classic-builder one
// is verbatim from a real daemon (v0.3.8-rc1 drill, `FROM --platform=$BUILDPLATFORM`).
func TestBuildImageFailsOnStreamedDaemonErrors(t *testing.T) {
	const platformErr = `failed to parse platform : \"\" is an invalid OS component of \"\": invalid argument`
	for _, tc := range []struct {
		name         string
		body         string
		imageExists  bool
		wantErr      string
		wantOutput   []string
		notInOutput  []string
		wantInspects int32
	}{
		{
			name: "successful build",
			body: `{"stream":"Step 1/2 : FROM alpine:3.20\n"}
{"status":"Pulling from library/alpine","id":"3.20"}
{"status":"Downloading","progressDetail":{"current":1,"total":2},"progress":"[=====>     ]","id":"abc123"}
{"status":"Digest: sha256:deadbeef"}
{"stream":"Step 2/2 : RUN echo built\n"}
{"stream":"built\n"}
{"aux":{"ID":"sha256:0123"}}
{"stream":"Successfully tagged app:test\n"}`,
			imageExists:  true,
			wantOutput:   []string{"Step 1/2 : FROM alpine:3.20\n", "3.20: Pulling from library/alpine\n", "Digest: sha256:deadbeef\n", "built\n", "Successfully tagged app:test\n"},
			notInOutput:  []string{"Downloading", "[=====>"},
			wantInspects: 1,
		},
		{
			name: "classic builder rejects a BuildKit platform arg",
			body: `{"stream":"Step 1/2 : FROM --platform=$BUILDPLATFORM alpine:3.20"}
{"stream":"\n"}
{"error":"` + platformErr + `","errorDetail":{"message":"` + platformErr + `"}}`,
			wantErr:    "failed to parse platform",
			wantOutput: []string{"Step 1/2 : FROM --platform=$BUILDPLATFORM alpine:3.20"},
		},
		{
			name:    "failed RUN step",
			body:    `{"stream":"Step 2/2 : RUN exit 3\n"}` + "\n" + `{"errorDetail":{"code":3,"message":"The command '/bin/sh -c exit 3' returned a non-zero code: 3"},"error":"The command '/bin/sh -c exit 3' returned a non-zero code: 3"}`,
			wantErr: "returned a non-zero code: 3",
		},
		{
			name:    "error field without errorDetail",
			body:    `{"error":"COPY failed: file not found in build context"}`,
			wantErr: "COPY failed: file not found in build context",
		},
		{
			name:         "clean stream that produced no image",
			body:         `{"stream":"Step 1/1 : FROM scratch\n"}`,
			wantErr:      "build finished but produced no image app:test",
			wantInspects: 1,
		},
		{
			name:    "malformed stream",
			body:    `{"stream":"Step 1/1`,
			wantErr: "reading build response",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var inspects atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case strings.HasSuffix(r.URL.Path, "/build"):
					require.Equal(t, "app:test", r.URL.Query().Get("t"))
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusOK)
					_, _ = fmt.Fprint(w, tc.body)
				case strings.Contains(r.URL.Path, "/images/") && strings.HasSuffix(r.URL.Path, "/json"):
					inspects.Add(1)
					if !tc.imageExists {
						w.WriteHeader(http.StatusNotFound)
						_, _ = fmt.Fprint(w, `{"message":"No such image: app:test"}`)
						return
					}
					_, _ = fmt.Fprint(w, `{"Id":"sha256:0123","RepoTags":["app:test"]}`)
				default:
					t.Errorf("unexpected daemon request %s %s", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer server.Close()
			cli, err := dockerclient.NewClientWithOpts(dockerclient.WithHost("tcp://"+strings.TrimPrefix(server.URL, "http://")), dockerclient.WithVersion("1.47"))
			require.NoError(t, err)
			defer func() { _ = cli.Close() }()
			c := &Client{cli: cli}

			dir := t.TempDir()
			require.NoError(t, os.WriteFile(filepath.Join(dir, "Dockerfile"), []byte("FROM scratch\n"), 0o644))
			var out bytes.Buffer
			err = c.BuildImage(context.Background(), dir, "Dockerfile", "app:test", &out)

			if tc.wantErr == "" {
				require.NoError(t, err)
			} else {
				require.ErrorContains(t, err, tc.wantErr)
			}
			for _, s := range tc.wantOutput {
				require.Contains(t, out.String(), s)
			}
			for _, s := range tc.notInOutput {
				require.NotContains(t, out.String(), s)
			}
			// A streamed error must stop before the image check: there is nothing to
			// inspect, and the daemon's message is the one worth showing.
			require.Equal(t, tc.wantInspects, inspects.Load(), "image inspections")
		})
	}
}

// Output is optional; a nil writer must not panic or swallow errors.
func TestReadBuildStreamNilOutput(t *testing.T) {
	require.NoError(t, readBuildStream(strings.NewReader(`{"stream":"ok\n"}{"status":"done"}`), nil))
	require.ErrorContains(t, readBuildStream(strings.NewReader(`{"errorDetail":{"message":"boom"}}`), nil), "boom")
}
