package dockerfile

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/belune-hq/belune/internal/build"
	"github.com/belune-hq/belune/internal/runtime"
)

// fakeRuntime implements only what the Dockerfile builder calls; anything else
// panics on the nil embedded interface, which is the point.
type fakeRuntime struct {
	runtime.ContainerRuntime
	classicCalls int
	loadErr      error
	loaded       bytes.Buffer
}

func (f *fakeRuntime) BuildImage(_ context.Context, _, _, _ string, _ io.Writer) error {
	f.classicCalls++
	return nil
}

func (f *fakeRuntime) LoadImage(_ context.Context, tarball io.Reader, _ string, _ io.Writer) error {
	if f.loadErr != nil {
		return f.loadErr
	}
	_, err := io.Copy(&f.loaded, tarball)
	return err
}

func reachable() error { return nil }

func TestBuildUsesBuildKitAndLoadsItsExport(t *testing.T) {
	rt := &fakeRuntime{}
	b := &Builder{runtime: rt, checkBuildKit: reachable, solve: func(_ context.Context, _ build.BuildOptions, dockerfile string, export io.WriteCloser) error {
		require.Equal(t, "deploy/Dockerfile", dockerfile)
		_, err := io.WriteString(export, "image-tarball")
		return err
	}}
	_, err := b.Build(context.Background(), build.BuildOptions{SourceDir: t.TempDir(), DockerfilePath: "deploy/Dockerfile", ImageTag: "app:1"})
	require.NoError(t, err)
	require.Equal(t, "image-tarball", rt.loaded.String())
	require.Zero(t, rt.classicCalls)
}

func TestBuildFallsBackToClassicWhenBuildKitIsDown(t *testing.T) {
	rt := &fakeRuntime{}
	b := &Builder{runtime: rt, checkBuildKit: func() error { return errors.New("dial tcp: connection refused") }, solve: func(context.Context, build.BuildOptions, string, io.WriteCloser) error {
		t.Fatal("solve must not run when BuildKit is unreachable")
		return nil
	}}
	var out bytes.Buffer
	_, err := b.Build(context.Background(), build.BuildOptions{SourceDir: t.TempDir(), ImageTag: "app:1", StdoutWriter: &out})
	require.NoError(t, err)
	require.Equal(t, 1, rt.classicCalls)
	require.Contains(t, out.String(), "classic builder", "the log must say why BuildKit features will not work")
	require.Contains(t, out.String(), "connection refused")
}

// Each side must release the other when it fails, or a deploy hangs until its
// timeout with the real cause unreported.
func TestBuildKitFailureNeitherSideHangs(t *testing.T) {
	t.Run("solve fails before exporting", func(t *testing.T) {
		rt := &fakeRuntime{}
		b := &Builder{runtime: rt, checkBuildKit: reachable, solve: func(context.Context, build.BuildOptions, string, io.WriteCloser) error {
			return errors.New("process \"/bin/sh -c exit 7\" did not complete successfully: exit code: 7")
		}}
		err := buildWithin(t, b)
		require.ErrorContains(t, err, "exit code: 7")
	})
	t.Run("daemon rejects the tarball mid-export", func(t *testing.T) {
		rt := &fakeRuntime{loadErr: errors.New("load image: unexpected EOF")}
		b := &Builder{runtime: rt, checkBuildKit: reachable, solve: func(ctx context.Context, _ build.BuildOptions, _ string, export io.WriteCloser) error {
			chunk := []byte(strings.Repeat("x", 32<<10))
			for {
				if _, err := export.Write(chunk); err != nil {
					return err
				}
			}
		}}
		err := buildWithin(t, b)
		require.ErrorContains(t, err, "unexpected EOF")
	})
}

func buildWithin(t *testing.T, b *Builder) error {
	t.Helper()
	done := make(chan error, 1)
	go func() {
		_, err := b.Build(context.Background(), build.BuildOptions{SourceDir: t.TempDir(), ImageTag: "app:1"})
		done <- err
	}()
	select {
	case err := <-done:
		require.Error(t, err)
		return err
	case <-time.After(10 * time.Second):
		t.Fatal("build hung: a failed side did not release the other")
		return nil
	}
}

func TestBuildRejectsDockerfileOutsideTheRepository(t *testing.T) {
	b := &Builder{runtime: &fakeRuntime{}, checkBuildKit: reachable, solve: func(context.Context, build.BuildOptions, string, io.WriteCloser) error {
		t.Fatal("must be refused before any build starts")
		return nil
	}}
	for _, p := range []string{"../Dockerfile", "../../etc/Dockerfile", "deploy/../../Dockerfile", "/etc/Dockerfile", ".."} {
		_, err := b.Build(context.Background(), build.BuildOptions{SourceDir: t.TempDir(), DockerfilePath: p, ImageTag: "app:1"})
		require.Error(t, err, p)
	}
	for _, p := range []string{"Dockerfile", "deploy/api.Dockerfile", "./Dockerfile", "a/../Dockerfile", "..Dockerfile"} {
		require.NoError(t, checkInsideContext(p), p)
	}
}
