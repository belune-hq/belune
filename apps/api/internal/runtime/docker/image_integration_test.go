//go:build integration_docker

package docker

import (
	"archive/tar"
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/docker/docker/api/types/container"
	"github.com/stretchr/testify/require"
)

func TestBuildImagePreservesContextSymlink(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	c := newTestClient(t)
	root := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(root, "Dockerfile"), []byte("FROM scratch\nCOPY . /context/\n"), 0644))
	require.NoError(t, os.WriteFile(filepath.Join(root, "target"), []byte("non-empty contents"), 0644))
	require.NoError(t, os.Symlink("target", filepath.Join(root, "link")))
	tag := uniqueName(t, "symlink") + ":test"
	require.NoError(t, c.BuildImage(ctx, root, "Dockerfile", tag, nil))
	t.Cleanup(func() { _ = c.RemoveImage(context.Background(), tag) })
	// Inspect Docker's actual filesystem rather than trusting the return value
	// alone: this test predates BuildImage reading the stream for errors.
	ctr, err := c.cli.ContainerCreate(ctx, &container.Config{Image: tag, Cmd: []string{"/unused"}}, nil, nil, nil, "")
	require.NoError(t, err)
	t.Cleanup(func() { _ = c.cli.ContainerRemove(context.Background(), ctr.ID, container.RemoveOptions{Force: true}) })
	stream, err := c.cli.ContainerExport(ctx, ctr.ID)
	require.NoError(t, err)
	defer stream.Close()
	tr := tar.NewReader(stream)
	found := false
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		require.NoError(t, err)
		if h.Name == "context/link" {
			found = true
			require.Equal(t, byte(tar.TypeSymlink), h.Typeflag)
			require.Equal(t, "target", h.Linkname)
		}
	}
	require.True(t, found, "built image must contain the symlink")
}

// A real daemon reports a failed build inside a 200 stream. Before the stream was
// read, this returned nil and the deploy died later on "No such image" (found by
// the v0.3.8-rc1 drill). A missing COPY source fails under the classic builder
// and BuildKit alike, without network, so this survives a builder change; the
// drill's own Dockerfile shape is replayed verbatim in build_stream_test.go.
func TestBuildImageFailsOnStreamedBuildError(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	c := newTestClient(t)
	root := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(root, "Dockerfile"), []byte("FROM scratch\nCOPY does-not-exist /x\n"), 0644))
	tag := uniqueName(t, "streamerr") + ":test"
	var out bytes.Buffer
	err := c.BuildImage(ctx, root, "Dockerfile", tag, &out)
	t.Cleanup(func() { _ = c.RemoveImage(context.Background(), tag) })
	require.Error(t, err)
	require.Contains(t, err.Error(), "does-not-exist")
	require.Contains(t, out.String(), "COPY does-not-exist /x", "the failing step is in the build log")
}

func TestBuildImageStreamsOutput(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	c := newTestClient(t)
	root := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(root, "Dockerfile"), []byte("FROM scratch\nCOPY marker /marker\n"), 0644))
	require.NoError(t, os.WriteFile(filepath.Join(root, "marker"), []byte("x"), 0644))
	tag := uniqueName(t, "streamok") + ":test"
	var out bytes.Buffer
	require.NoError(t, c.BuildImage(ctx, root, "Dockerfile", tag, &out))
	t.Cleanup(func() { _ = c.RemoveImage(context.Background(), tag) })
	require.Contains(t, out.String(), "COPY marker /marker", "build steps reach the log")
}
