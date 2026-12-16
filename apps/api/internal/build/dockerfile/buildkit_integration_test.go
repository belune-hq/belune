//go:build integration_docker

package dockerfile

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/belune-hq/belune/internal/build"
	"github.com/belune-hq/belune/internal/build/buildkit"
	"github.com/belune-hq/belune/internal/runtime"
	dockerrt "github.com/belune-hq/belune/internal/runtime/docker"
)

// These run a real BuildKit daemon (BUILDKIT_HOST) and the real Docker daemon.
// An unreachable BuildKit FAILS rather than skips: a skip here would let the
// classic fallback pass for the BuildKit path, which is what this suite proves.
func newIntegrationBuilder(t *testing.T) (*Builder, *dockerrt.Client) {
	t.Helper()
	require.NoError(t, buildkit.Check(), "these tests need a BuildKit daemon at BUILDKIT_HOST")
	rt, err := dockerrt.New()
	require.NoError(t, err)
	t.Cleanup(func() { _ = rt.Close() })
	return New(rt), rt
}

func tagFor(t *testing.T, prefix string) string {
	t.Helper()
	var b [6]byte
	_, err := rand.Read(b[:])
	require.NoError(t, err)
	return "belune-it-" + prefix + "-" + hex.EncodeToString(b[:]) + ":test"
}

func writeFiles(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for name, body := range files {
		p := filepath.Join(root, name)
		require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o755))
		require.NoError(t, os.WriteFile(p, []byte(body), 0o644))
	}
	return root
}

// runIn runs cmd in a throwaway container from image and returns its output.
func runIn(t *testing.T, rt *dockerrt.Client, image string, cmd ...string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	var stdout, stderr bytes.Buffer
	code, err := rt.RunHelper(ctx, runtime.ContainerConfig{Image: image, Cmd: cmd}, nil, &stdout, &stderr)
	require.NoError(t, err)
	require.Zero(t, code, stderr.String())
	return stdout.String()
}

// The Dockerfile shape the v0.3.8-rc1 drill failed on: BuildKit's automatic
// platform args, empty under the classic builder.
func TestBuildKitBuildsPlatformArgs(t *testing.T) {
	b, rt := newIntegrationBuilder(t)
	root := writeFiles(t, map[string]string{
		"Dockerfile": "FROM --platform=$BUILDPLATFORM busybox:1.37 AS build\nARG TARGETARCH\nRUN echo \"arch=$TARGETARCH\" > /arch\nFROM busybox:1.37\nCOPY --from=build /arch /arch\nCMD [\"cat\", \"/arch\"]\n",
	})
	tag := tagFor(t, "platform")
	t.Cleanup(func() { _ = rt.RemoveImage(context.Background(), tag) })
	var out bytes.Buffer
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	_, err := b.Build(ctx, build.BuildOptions{SourceDir: root, ImageTag: tag, StdoutWriter: &out})
	require.NoError(t, err, out.String())
	require.NotContains(t, out.String(), "classic builder", "must not have fallen back")
	require.Contains(t, out.String(), "RUN echo", "BuildKit progress reaches the build log")
	require.Regexp(t, `arch=(amd64|arm64)`, runIn(t, rt, tag, "cat", "/arch"))
}

func TestBuildKitFailedStepFailsTheBuild(t *testing.T) {
	b, rt := newIntegrationBuilder(t)
	root := writeFiles(t, map[string]string{"Dockerfile": "FROM busybox:1.37\nRUN echo about-to-fail && exit 7\n"})
	tag := tagFor(t, "fail")
	t.Cleanup(func() { _ = rt.RemoveImage(context.Background(), tag) })
	var out bytes.Buffer
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	_, err := b.Build(ctx, build.BuildOptions{SourceDir: root, ImageTag: tag, StdoutWriter: &out})
	require.Error(t, err)
	require.Contains(t, err.Error(), "exit code: 7")
	require.Contains(t, out.String(), "about-to-fail", "the failing step's output is in the log")
	require.NoError(t, ctx.Err(), "a failed solve must not leave the loader waiting")
	exists, err := rt.ImageExists(context.Background(), tag)
	require.NoError(t, err)
	require.False(t, exists, "no image may be tagged after a failed build")
}

// A custom Dockerfile path: the Dockerfile lives in a subdirectory, COPY still
// resolves against the repository root, and .dockerignore applies.
func TestBuildKitCustomDockerfilePathAndDockerignore(t *testing.T) {
	b, rt := newIntegrationBuilder(t)
	root := writeFiles(t, map[string]string{
		"deploy/api.Dockerfile": "FROM busybox:1.37\nCOPY . /src/\n",
		"app.txt":               "kept",
		"secret.env":            "ignored",
		".dockerignore":         "secret.env\n",
	})
	tag := tagFor(t, "path")
	t.Cleanup(func() { _ = rt.RemoveImage(context.Background(), tag) })
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	var out bytes.Buffer
	_, err := b.Build(ctx, build.BuildOptions{SourceDir: root, DockerfilePath: "deploy/api.Dockerfile", ImageTag: tag, StdoutWriter: &out})
	require.NoError(t, err, out.String())
	listing := runIn(t, rt, tag, "ls", "/src")
	require.Contains(t, listing, "app.txt")
	require.NotContains(t, listing, "secret.env")
}

// v0.3.4 regression: a symlink in the context failed every build.
func TestBuildKitPreservesContextSymlink(t *testing.T) {
	b, rt := newIntegrationBuilder(t)
	root := writeFiles(t, map[string]string{"Dockerfile": "FROM busybox:1.37\nCOPY . /context/\n", "target": "non-empty contents"})
	require.NoError(t, os.Symlink("target", filepath.Join(root, "link")))
	tag := tagFor(t, "symlink")
	t.Cleanup(func() { _ = rt.RemoveImage(context.Background(), tag) })
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	var out bytes.Buffer
	_, err := b.Build(ctx, build.BuildOptions{SourceDir: root, ImageTag: tag, StdoutWriter: &out})
	require.NoError(t, err, out.String())
	require.Equal(t, "target\n", runIn(t, rt, tag, "readlink", "/context/link"))
}
