package portproxy

import (
	"encoding/json"
	"fmt"

	"github.com/hibiken/asynq"
	"github.com/jackc/pgx/v5/pgtype"
)

// The reconcile task is built here, not in internal/worker, so that
// internal/service can enqueue it: worker imports service.

// TaskReconcile makes one application's port-proxy container match its
// application_ports rows.
const TaskReconcile = "app_ports:reconcile"

// ReconcilePayload is the task's JSON.
type ReconcilePayload struct {
	ApplicationID string `json:"application_id"`
}

// NewReconcileTask builds the per-application task. Retried a few times: a Docker
// hiccup or a Caddy container that is mid-restart should not leave a port down until
// the next sweep.
func NewReconcileTask(appID pgtype.UUID) (*asynq.Task, []asynq.Option, error) {
	body, err := json.Marshal(ReconcilePayload{ApplicationID: appID.String()})
	if err != nil {
		return nil, nil, fmt.Errorf("marshal reconcile payload: %w", err)
	}
	return asynq.NewTask(TaskReconcile, body), []asynq.Option{asynq.MaxRetry(3)}, nil
}
