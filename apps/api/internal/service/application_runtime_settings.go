package service

import (
	"bytes"
	"context"
	"encoding/json"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/belune-hq/belune/internal/runtimesettings"
	"github.com/belune-hq/belune/internal/store/generated"
)

// SetRuntimeSettings REPLACES the whole settings document and returns it as stored.
// Member-level; see change_errors.go.
func (s *ApplicationService) SetRuntimeSettings(ctx context.Context, q *generated.Queries, appID pgtype.UUID, in runtimesettings.Settings) ([]byte, error) {
	app, err := q.GetApplication(ctx, appID)
	if err != nil {
		return nil, failed("failed to read application", err)
	}
	if err := runtimesettings.Validate(in, app.MemoryLimit); err != nil {
		return nil, badRequest(err.Error())
	}
	if len(in.ExtraHosts) > 0 {
		if err := s.childRefusal(ctx, q, app, "extra hosts",
			"Docker allows none on a shared network; remove them (names resolve as they do in %s)"); err != nil {
			return nil, err
		}
	}
	var buf bytes.Buffer
	if err := json.NewEncoder(&buf).Encode(in); err != nil {
		return nil, failed("failed to encode runtime settings", err)
	}
	doc := bytes.TrimSpace(buf.Bytes())
	if err := q.SetApplicationRuntimeSettings(ctx, generated.SetApplicationRuntimeSettingsParams{ID: appID, RuntimeSettings: doc}); err != nil {
		return nil, failed("failed to update runtime settings", err)
	}
	return doc, nil
}
