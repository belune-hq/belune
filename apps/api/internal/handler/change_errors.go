package handler

import (
	"errors"
	"net/http"

	"github.com/belune-hq/belune/internal/service"
)

// writeChangeError answers for an ApplicationService Set* method. fallback is the 500
// message for an error that carries none, such as a failed commit.
func writeChangeError(w http.ResponseWriter, r *http.Request, err error, fallback string) {
	var refusal *service.RefusalError
	var failure *service.FailureError
	switch {
	case errors.As(err, &refusal):
		writeError(w, refusal.Status, refusal.Message)
	case errors.As(err, &failure):
		writeServerError(w, r, failure.Message, failure.Err)
	default:
		writeServerError(w, r, fallback, err)
	}
}
