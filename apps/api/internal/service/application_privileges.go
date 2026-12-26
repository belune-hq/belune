package service

import (
	"context"
	"strings"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/belune-hq/belune/internal/privileges"
	"github.com/belune-hq/belune/internal/store/generated"
)

// SetPrivileges REPLACES the application's additional capabilities and devices, and
// returns the normalised lists. Admin + session at the route; see change_errors.go.
func (s *ApplicationService) SetPrivileges(ctx context.Context, q *generated.Queries, appID pgtype.UUID, capabilities, devices []string) ([]string, []string, error) {
	if _, err := s.TargetApplication(ctx, q, appID, ChangePrivileges); err != nil {
		return nil, nil, err
	}
	var problems []string
	caps, capErr := privileges.NormaliseCapabilities(capabilities)
	if capErr != nil {
		problems = append(problems, capErr.Error())
	}
	devs, devErr := privileges.NormaliseDevices(devices)
	if devErr != nil {
		problems = append(problems, devErr.Error())
	}
	if len(problems) > 0 {
		return nil, nil, badRequest(strings.Join(problems, "; "))
	}
	if err := q.SetApplicationPrivileges(ctx, generated.SetApplicationPrivilegesParams{
		ID: appID, AdditionalCapabilities: caps, Devices: devs,
	}); err != nil {
		return nil, nil, failed("failed to update privileges", err)
	}
	return caps, devs, nil
}
