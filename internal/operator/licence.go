package operator

import (
	"context"

	openapi_types "github.com/oapi-codegen/runtime/types"

	"github.com/lecorrr/cctv-platform/internal/gen/operatorapi"
)

func (s *server) GetLicence(ctx context.Context, _ operatorapi.GetLicenceRequestObject) (operatorapi.GetLicenceResponseObject, error) {
	view, err := s.Licence.Current(ctx)
	if err != nil {
		return nil, err
	}
	answer := operatorapi.GetLicence200JSONResponse{State: operatorapi.LicenceState(view.State), Installation: view.Installation, Features: []string{}}
	answer.Cameras.Used, answer.Cameras.Covered = view.Usage.Cameras, view.Cameras()
	if view.AllowsSearch() == nil {
		answer.Features = append(answer.Features, "search")
	}
	for _, f := range view.Features() {
		answer.Features = append(answer.Features, string(f))
	}
	if !view.Until.IsZero() {
		answer.Until = new(view.Until.UTC())
	}
	if view.Terms != nil {
		answer.Customer, answer.LastDay = &view.Terms.Customer, &openapi_types.Date{Time: view.Terms.Until.Add(-1)}
	}
	if view.Problem != "" {
		answer.Problem = &view.Problem
	}
	return answer, nil
}
