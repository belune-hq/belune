package handler_test

import (
	"context"
	"testing"

	"github.com/belune-hq/belune/internal/service"
)

// runAuditService starts an audit writer for one test and, at cleanup, waits for
// it to finish. Cancelling is not enough: Run drains its buffer after the cancel,
// so a writer that is only cancelled can still be inserting into audit_logs while
// the next test's resetDB TRUNCATEs. The insert locks audit_logs and, for its
// foreign key, users; TRUNCATE takes the tables one by one, and Postgres kills one
// of the two as a deadlock (TestCrowdSecUpdate_RejectsAMalformedBody, 2026-12-25).
func runAuditService(t *testing.T) *service.AuditService {
	t.Helper()
	auditSvc := service.NewAuditService(env.Queries)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { auditSvc.Run(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	return auditSvc
}
