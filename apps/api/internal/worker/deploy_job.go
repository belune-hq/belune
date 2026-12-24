package worker

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"time"

	"github.com/docker/docker/pkg/stdcopy"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"

	"github.com/belune-hq/belune/internal/depwait"
	"github.com/belune-hq/belune/internal/pkg/redact"
	"github.com/belune-hq/belune/internal/runtime"
	"github.com/belune-hq/belune/internal/status"
)

const (
	// defaultJobTimeout is applications.job_timeout_seconds when NULL.
	defaultJobTimeout = 900 * time.Second
	// MaxJobTimeoutSeconds caps what an application may ask for. The deploy task's own
	// timeout is TASK_TIMEOUT_MINUTES (default 45) and it covers the BUILD as well, so
	// 2400s (40 min) is the longest a job can run and still leave room for a build
	// before asynq cancels the whole task mid-run.
	MaxJobTimeoutSeconds = 2400
	MinJobTimeoutSeconds = 10
	// jobLogDrain bounds how long, after the job exits, we wait for its last output to
	// reach the deploy log.
	jobLogDrain = 10 * time.Second
)

func isJob(dc *deployContext) bool { return dc.app.RunMode == depwait.RunModeJob }

// runJob is the deploy path for a job application: ONE container, run to completion.
// It replaces stages 4-5 (workers, roll or recreate); a job has no route, no health
// gate and no replicas.
//
// The finished container is KEPT (restart policy "no", never AutoRemove), so the Logs
// tab still shows the last run; the next run removes it first.
func (h *TaskHandler) runJob(ctx context.Context, dc *deployContext, rootSpan trace.Span) error {
	t := dc.routable
	timeout := defaultJobTimeout
	if dc.app.JobTimeoutSeconds.Valid {
		timeout = time.Duration(dc.app.JobTimeoutSeconds.Int32) * time.Second
	}

	if budget, clamped := h.budgetWithinTask(ctx, timeout); clamped {
		dc.log.Logf("%s", clampNotice("job", budget))
		timeout = budget
	}
	dc.log.Logf("Running the job (timeout %s)", timeout.Round(time.Second))
	// The previous run's container, and any stray one of the legacy names.
	if err := runStage(ctx, "deploy.job_cleanup", func(ctx context.Context) error {
		h.cleanupLegacyNames(ctx, dc)
		removeContainer(ctx, dc, t.containerName)
		return nil
	}); err != nil {
		return h.failJob(ctx, dc, rootSpan, err.Error())
	}
	// From here the previous run's logs are gone, so a failure is the job's own.
	dc.cleanedUp = true

	if err := runStage(ctx, "deploy.job_start", func(ctx context.Context) error {
		return h.createAndStart(ctx, dc, t)
	}); err != nil {
		return h.failJob(ctx, dc, rootSpan, fmt.Sprintf("create container: %v", err))
	}
	// createAndStart registers a compensator that removes the container on a later
	// failure. A job's container is the evidence of what went wrong, so it stays.
	dc.compensators = nil

	// Follow the output into the deploy log while it runs.
	logsDone := make(chan struct{})
	var logs io.ReadCloser
	if rc, err := dc.runtime.ContainerLogs(ctx, t.containerID, true); err != nil {
		slog.Warn("could not follow the job's output", "container", t.containerName, "error", err)
		close(logsDone)
	} else {
		logs = rc
		go func() {
			defer close(logsDone)
			// ContainerLogs asks Docker for timestamps (its other callers need them),
			// and every deploy-log line already carries its own, so strip Docker's.
			out, errw := newTimestampStripper(dc.log.Stdout()), newTimestampStripper(dc.log.Stderr())
			_, _ = stdcopy.StdCopy(out, errw, rc)
			out.Flush()
			errw.Flush()
		}()
	}
	drainLogs := func() {
		select {
		case <-logsDone:
		case <-time.After(jobLogDrain):
		}
		if logs != nil {
			_ = logs.Close()
		}
	}

	wctx, cancel := context.WithTimeout(ctx, timeout)
	code, err := dc.runtime.WaitContainer(wctx, t.containerID)
	timedOut := errors.Is(wctx.Err(), context.DeadlineExceeded) && ctx.Err() == nil
	cancel()

	if timedOut || ctx.Err() != nil {
		// Stop with the app's own grace, on a context the task's deadline cannot cancel
		// mid-stop (a cancelled stop leaves the container up and the next call a no-op).
		// Also when the TASK ended first: a job left running with no deployment to own
		// it would never have its outcome recorded.
		stopCtx, stop := context.WithTimeout(context.WithoutCancel(ctx), runtime.MaxStopGrace+10*time.Second)
		if serr := dc.runtime.StopContainer(stopCtx, t.containerID); serr != nil {
			slog.Warn("could not stop the job", "container", t.containerName, "error", serr)
		}
		stop()
		drainLogs()
		if timedOut {
			return h.failJob(ctx, dc, rootSpan, fmt.Sprintf("timed out after %s", timeout.Round(time.Second)))
		}
		return h.failJob(ctx, dc, rootSpan, taskEnded(ctx)+" while the job was running")
	}
	drainLogs()
	if err != nil {
		return h.failJob(ctx, dc, rootSpan, fmt.Sprintf("waiting for the job: %v", err))
	}
	if code != 0 {
		return h.failJob(ctx, dc, rootSpan, fmt.Sprintf("exited with code %d", code))
	}

	dc.log.Logf("Job finished: exit code 0")
	rootSpan.SetAttributes(attribute.String("container.id", t.containerID))
	rootSpan.SetStatus(codes.Ok, "job completed")
	if err := runStage(ctx, "deploy.finalize", func(ctx context.Context) error { return h.finalize(ctx, dc) }); err != nil {
		slog.Error("failed to commit job success status", "application_id", dc.payload.ApplicationID, "error", err)
		recordSpanErr(rootSpan, err)
	} else {
		h.notifyDeployment(ctx, dc.deploymentID, status.DeploymentSuccess, "deploy", "")
	}
	return nil
}

// failJob records a failed run. The application ends as 'error', agreeing with what the
// event watcher writes from the container's die event for a non-zero exit.
func (h *TaskHandler) failJob(ctx context.Context, dc *deployContext, rootSpan trace.Span, msg string) error {
	dc.log.Logf("Job failed: %s", redact.Error(msg))
	h.failDeployment(ctx, dc, "deploy", msg)
	err := errors.New(msg)
	recordSpanErr(rootSpan, err)
	return fmt.Errorf("job: %w", err)
}

// timestampStripper forwards whole lines, minus the RFC3339Nano prefix Docker puts
// on each when asked for timestamps. A partial line is held until its newline (or
// Flush), so a prefix split across two writes is still recognised.
type timestampStripper struct {
	w   io.Writer
	buf []byte
}

func newTimestampStripper(w io.Writer) *timestampStripper { return &timestampStripper{w: w} }

func (s *timestampStripper) Write(p []byte) (int, error) {
	s.buf = append(s.buf, p...)
	for {
		i := bytes.IndexByte(s.buf, '\n')
		if i < 0 {
			break
		}
		s.emit(s.buf[:i+1])
		s.buf = s.buf[i+1:]
	}
	return len(p), nil
}

// Flush forwards a final line that never got its newline.
func (s *timestampStripper) Flush() {
	if len(s.buf) > 0 {
		s.emit(append(s.buf, '\n'))
		s.buf = nil
	}
}

func (s *timestampStripper) emit(line []byte) {
	if i := bytes.IndexByte(line, ' '); i > 0 && i <= 36 {
		if _, err := time.Parse(time.RFC3339Nano, string(line[:i])); err == nil {
			line = line[i+1:]
		}
	}
	_, _ = s.w.Write(line)
}
