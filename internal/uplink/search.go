package uplink

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"google.golang.org/protobuf/proto"

	"github.com/lecorrr/cctv-platform/internal/audit"
	"github.com/lecorrr/cctv-platform/internal/exchange"
	"github.com/lecorrr/cctv-platform/internal/gen/exchangev1"
	"github.com/lecorrr/cctv-platform/internal/licence"
	"github.com/lecorrr/cctv-platform/internal/link"
	"github.com/lecorrr/cctv-platform/internal/search"
)

// search answers a search of somebody at the centre. The site decides for itself whether it does, and writes it down
// before it looks.
func (s *session) search(ctx context.Context, _ uuid.UUID, msg *exchangev1.SearchRequest) (proto.Message, error) {
	site, err := s.Store.Uplink(ctx)
	if err != nil {
		return nil, err
	}
	if !site.Searches {
		return nil, link.Refuse(errors.New("this site does not let its centre search"))
	}
	view, err := s.Licence.Current(ctx)
	if err != nil {
		return nil, err
	}
	if err := view.Allows(licence.Exchange); err != nil {
		return nil, link.Refuse(err)
	}
	query, err := exchange.QueryFromProto(msg)
	if err != nil {
		return nil, link.Refuse(err)
	}
	cameras, err := s.Store.EveryCamera(ctx)
	if err != nil {
		return nil, err
	}
	names := make(map[uuid.UUID]string, len(cameras))
	for _, c := range cameras {
		names[c.ID] = c.Name
		query.Cameras = append(query.Cameras, c.ID)
	}
	err = s.Store.RecordAudit(ctx, audit.Entry{
		Actor: "centre:" + msg.GetAskedBy(), Action: audit.DetectionSearch, Reason: msg.GetReason(),
		Details: audit.Details("from", query.From, "to", query.To, "cameras", len(query.Cameras), "plate", msg.GetPlate().GetText(),
			"match", msg.GetPlate().GetMatch(), "vehicle_classes", query.VehicleClasses, "colours", query.Colours),
	})
	if err != nil {
		return nil, err
	}
	found, err := s.Events.Search(ctx, query)
	if errors.Is(err, search.ErrInvalid) {
		return nil, link.Refuse(err)
	}
	if err != nil {
		return nil, err
	}
	answer := &exchangev1.SearchResponse{Detections: make([]*exchangev1.SiteDetection, len(found))}
	for i, r := range found {
		answer.Detections[i] = exchange.ResultToProto(r, names[r.CameraID])
	}
	return answer, nil
}
