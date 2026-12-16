package railpack

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/exec"

	"github.com/belune-hq/belune/internal/build"
	"github.com/belune-hq/belune/internal/build/buildkit"
)

type Builder struct{}

func New() *Builder {
	return &Builder{}
}

func (b *Builder) Name() string { return "railpack" }

func (b *Builder) CanBuild(ctx context.Context, sourceDir string) bool {
	if _, err := exec.LookPath("railpack"); err != nil {
		slog.Debug("railpack CLI not found, skipping railpack builder")
		return false
	}
	return true
}

// CheckBuildKit verifies that the BuildKit daemon is reachable via TCP.
func CheckBuildKit() error { return buildkit.Check() }

func (b *Builder) Build(ctx context.Context, opts build.BuildOptions) (*build.BuildResult, error) {
	if err := CheckBuildKit(); err != nil {
		return nil, err
	}

	args := []string{
		"build", opts.SourceDir,
		"--name", opts.ImageTag,
	}

	for k, v := range opts.Env {
		args = append(args, "--env", fmt.Sprintf("%s=%s", k, v))
	}

	slog.Info("running railpack build", "image", opts.ImageTag, "source", opts.SourceDir)
	cmd := exec.CommandContext(ctx, "railpack", args...)
	cmd.Env = append(os.Environ(), "BUILDKIT_HOST="+buildkit.Host())

	// stdout and stderr stream separately so each line's originating stream is
	// recorded (nil writer = discarded).
	cmd.Stdout = opts.StdoutWriter
	cmd.Stderr = opts.StderrWriter

	if err := cmd.Run(); err != nil {
		// The full build output is streamed to the stdout/stderr writers and
		// persisted as the deployment's build_logs, so keep the error itself
		// concise (it becomes the deployment's error_message) rather than
		// duplicating the entire output there.
		return nil, fmt.Errorf("railpack build failed: %w", err)
	}

	return &build.BuildResult{
		ImageTag: opts.ImageTag,
	}, nil
}
