package service

import (
	"context"
	"net/http"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/belune-hq/belune/internal/store/generated"
)

// The Set* methods on ApplicationService are the only writers of an application's
// capabilities (host mounts, ports, runtime settings, privileges, dependencies, run
// mode, network parent). They check NO role and write NO audit row: the caller has
// already decided the actor may make this change, and records it.
//
// Each takes the *generated.Queries to use for every read and write, so a caller can
// put several of them in one transaction and they see each other's uncommitted rows.

// RefusalError is a change the rules do not allow. Status is the HTTP status the API
// answers with and Message is its error body.
type RefusalError struct {
	Status  int
	Message string
}

func (e *RefusalError) Error() string { return e.Message }

// FailureError is a step that broke rather than refused. Message is what the API may
// say to the client; Err is for the log only, and may be nil.
type FailureError struct {
	Message string
	Err     error
}

func (e *FailureError) Error() string {
	if e.Err == nil {
		return e.Message
	}
	return e.Message + ": " + e.Err.Error()
}

func (e *FailureError) Unwrap() error { return e.Err }

func badRequest(msg string) error { return &RefusalError{Status: http.StatusBadRequest, Message: msg} }
func conflict(msg string) error   { return &RefusalError{Status: http.StatusConflict, Message: msg} }
func failed(msg string, err error) error {
	return &FailureError{Message: msg, Err: err}
}

// CapabilityChange names a change that a preview application may never receive. A
// preview runs untrusted PR code and is redeployed on every push, and every endpoint
// takes any application id.
type CapabilityChange int

const (
	ChangeHostMounts CapabilityChange = iota
	ChangePorts
	ChangePrivileges
	ChangeDependencies
	ChangeRunMode
	ChangeNetworkParent
	ChangeNetworkAlias
)

var previewRefusals = map[CapabilityChange]string{
	ChangeHostMounts:    "preview deployments cannot mount host paths; add the mount to the parent application",
	ChangePorts:         "preview deployments cannot publish ports; add the port to the parent application",
	ChangePrivileges:    "preview deployments cannot be given capabilities or devices",
	ChangeDependencies:  "preview deployments cannot have dependencies; add them to the parent application",
	ChangeRunMode:       "a preview deployment is always a service",
	ChangeNetworkParent: "preview deployments cannot share a network",
	ChangeNetworkAlias:  "preview deployments cannot have a network alias",
}

// TargetApplication loads the application a change is aimed at, refusing a missing one
// and a preview. Every Set* method runs it; a handler also calls it before decoding
// the body, so a preview is told it is a preview whatever it sent.
func (s *ApplicationService) TargetApplication(ctx context.Context, q *generated.Queries, appID pgtype.UUID, change CapabilityChange) (generated.Application, error) {
	app, err := q.GetApplication(ctx, appID)
	if err != nil {
		return app, &RefusalError{Status: http.StatusNotFound, Message: "application not found"}
	}
	if app.ParentApplicationID.Valid {
		return app, badRequest(previewRefusals[change])
	}
	return app, nil
}
