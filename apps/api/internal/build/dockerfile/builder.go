package dockerfile

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	bkclient "github.com/moby/buildkit/client"
	"github.com/moby/buildkit/util/progress/progressui"
	"github.com/tonistiigi/fsutil"
	"golang.org/x/sync/errgroup"

	"github.com/belune-hq/belune/internal/build"
	"github.com/belune-hq/belune/internal/build/buildkit"
	"github.com/belune-hq/belune/internal/runtime"
)

type Builder struct {
	runtime runtime.ContainerRuntime
	// checkBuildKit and solve are seams for tests; production uses the sidecar.
	checkBuildKit func() error
	solve         func(ctx context.Context, opts build.BuildOptions, dockerfile string, export io.WriteCloser) error
}

func New(rt runtime.ContainerRuntime) *Builder {
	return &Builder{runtime: rt, checkBuildKit: buildkit.Check, solve: solveOnBuildKit}
}

func (b *Builder) Name() string { return "dockerfile" }

func (b *Builder) CanBuild(ctx context.Context, sourceDir string) bool {
	_, err := os.Stat(filepath.Join(sourceDir, "Dockerfile"))
	return err == nil
}

func (b *Builder) Build(ctx context.Context, opts build.BuildOptions) (*build.BuildResult, error) {
	dockerfilePath := opts.DockerfilePath
	if dockerfilePath == "" {
		dockerfilePath = "Dockerfile"
	}
	// BuildKit mounts the Dockerfile's directory from the host, so a path that
	// climbs out of the checkout would expose arbitrary host directories to the
	// build. The classic builder refused such paths on its own; keep that.
	if err := checkInsideContext(dockerfilePath); err != nil {
		return nil, err
	}

	// BuildKit is what `docker build` has used since Docker 23: the platform
	// args ($BUILDPLATFORM, TARGETARCH), RUN --mount, heredocs and # syntax=
	// exist only there. The classic builder stays as a fallback so an install
	// whose sidecar is down still builds what it built before, and the log says
	// why the rest fail.
	if err := b.checkBuildKit(); err != nil {
		slog.Warn("BuildKit unreachable, falling back to Docker's classic builder", "error", err)
		writeLine(opts.StdoutWriter, "BuildKit is unreachable, so this build uses Docker's classic builder, which does not support BuildKit-only Dockerfile features ($BUILDPLATFORM, RUN --mount, # syntax=). Check the buildkit service: "+err.Error())
		if err := b.runtime.BuildImage(ctx, opts.SourceDir, dockerfilePath, opts.ImageTag, opts.StdoutWriter); err != nil {
			return nil, fmt.Errorf("docker build: %w", err)
		}
		return &build.BuildResult{ImageTag: opts.ImageTag}, nil
	}

	if err := b.buildWithBuildKit(ctx, opts, dockerfilePath); err != nil {
		return nil, fmt.Errorf("docker build: %w", err)
	}
	return &build.BuildResult{ImageTag: opts.ImageTag}, nil
}

// buildWithBuildKit runs the build on the sidecar and streams the exported
// image straight into the host daemon, the same path railpack's images take.
// Whichever side fails first closes the pipe on the other, so neither waits
// forever, and errgroup reports that first, causal error.
func (b *Builder) buildWithBuildKit(ctx context.Context, opts build.BuildOptions, dockerfile string) error {
	pr, pw := io.Pipe()
	g, gctx := errgroup.WithContext(ctx)
	g.Go(func() error {
		err := b.solve(gctx, opts, dockerfile, pw)
		_ = pw.CloseWithError(err)
		return err
	})
	g.Go(func() error {
		err := b.runtime.LoadImage(gctx, pr, opts.ImageTag, opts.StdoutWriter)
		_ = pr.CloseWithError(err)
		return err
	})
	return g.Wait()
}

func solveOnBuildKit(ctx context.Context, opts build.BuildOptions, dockerfile string, export io.WriteCloser) error {
	c, err := bkclient.New(ctx, buildkit.Host())
	if err != nil {
		return fmt.Errorf("connect to BuildKit at %s: %w", buildkit.Host(), err)
	}
	defer func() { _ = c.Close() }()

	contextFS, err := fsutil.NewFS(opts.SourceDir)
	if err != nil {
		return fmt.Errorf("open build context: %w", err)
	}
	dockerfileFS, err := fsutil.NewFS(filepath.Join(opts.SourceDir, filepath.Dir(dockerfile)))
	if err != nil {
		return fmt.Errorf("open Dockerfile directory: %w", err)
	}

	solveOpt := bkclient.SolveOpt{
		Frontend: "dockerfile.v0",
		FrontendAttrs: map[string]string{
			"filename": filepath.Base(dockerfile),
		},
		LocalMounts: map[string]fsutil.FS{
			"context":    contextFS,
			"dockerfile": dockerfileFS,
		},
		Exports: []bkclient.ExportEntry{{
			Type:  bkclient.ExporterDocker,
			Attrs: map[string]string{"name": opts.ImageTag},
			Output: func(map[string]string) (io.WriteCloser, error) {
				return export, nil
			},
		}},
	}

	out := opts.StdoutWriter
	if out == nil {
		out = io.Discard
	}
	display, err := progressui.NewDisplay(out, progressui.PlainMode)
	if err != nil {
		return fmt.Errorf("build progress display: %w", err)
	}
	ch := make(chan *bkclient.SolveStatus)
	g, gctx := errgroup.WithContext(ctx)
	g.Go(func() error {
		_, err := c.Solve(gctx, nil, solveOpt, ch)
		return err
	})
	g.Go(func() error {
		// Drains the status channel until Solve closes it; display trouble
		// never fails a build.
		_, _ = display.UpdateFrom(context.WithoutCancel(gctx), ch)
		return nil
	})
	return g.Wait()
}

func checkInsideContext(dockerfile string) error {
	if filepath.IsAbs(dockerfile) {
		return fmt.Errorf("dockerfile path %q must be relative to the repository", dockerfile)
	}
	clean := filepath.Clean(dockerfile)
	if clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
		return fmt.Errorf("dockerfile path %q points outside the repository", dockerfile)
	}
	return nil
}

func writeLine(w io.Writer, line string) {
	if w != nil {
		_, _ = io.WriteString(w, line+"\n")
	}
}
