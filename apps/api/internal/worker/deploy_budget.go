package worker

import (
	"context"
	"errors"
	"fmt"
	"time"
)

const (
	// defaultTaskReserve is what must still fit inside the deploy task's deadline AFTER
	// the wait or the job: the failure writes (30s), and for a job the stop
	// (runtime.MaxStopGrace, 120s, + 10s) and the log drain (jobLogDrain). It is
	// deliberately round and generous: running out of it costs a shorter wait, running
	// out of the task deadline strands the deployment row.
	defaultTaskReserve = 3 * time.Minute
	// failureWriteTimeout bounds the DB writes that make a deployment row terminal.
	failureWriteTimeout = 30 * time.Second
)

// budgetWithinTask returns how long a stage configured for `configured` may really
// run: the lesser of that and the task's remaining time minus the reserve. clamped is
// true when the task limit, not the configuration, decides. The deploy task runs under
// asynq.Timeout (TASK_TIMEOUT_MINUTES, 45 by default) and the build, the wait and a
// job each have their own larger budgets, so their sum can exceed it. A deploy that
// runs into the task deadline cannot write its own failure, and nothing sweeps a row
// left `deploying`, which every dependent would then wait on forever.
func (h *TaskHandler) budgetWithinTask(ctx context.Context, configured time.Duration) (budget time.Duration, clamped bool) {
	deadline, ok := ctx.Deadline()
	if !ok {
		return configured, false
	}
	reserve := h.TaskReserve
	if reserve <= 0 {
		reserve = defaultTaskReserve
	}
	avail := time.Until(deadline) - reserve
	if avail < configured {
		if avail < 0 {
			avail = 0
		}
		return avail, true
	}
	return configured, false
}

// taskEnded names why the deploy task's context ended, for a failure message.
func taskEnded(ctx context.Context) string {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return "the deploy task reached its time limit"
	}
	return "the deploy task was cancelled"
}

func clampNotice(what string, budget time.Duration) string {
	return fmt.Sprintf("The %s is limited to %s so the deploy finishes within its task time limit", what, budget.Round(time.Second))
}

// detachedWriteContext is for the DB writes that decide whether a deployment row ever
// becomes terminal: they must not be cancelled by the very deadline they are reporting.
func detachedWriteContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), failureWriteTimeout)
}
