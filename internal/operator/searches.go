package operator

import (
	"context"
	"fmt"

	"github.com/google/uuid"

	"github.com/lecorrr/cctv-platform/internal/audit"
	"github.com/lecorrr/cctv-platform/internal/clickhouse"
	"github.com/lecorrr/cctv-platform/internal/gen/operatorapi"
	"github.com/lecorrr/cctv-platform/internal/plate"
	"github.com/lecorrr/cctv-platform/internal/postgres"
	"github.com/lecorrr/cctv-platform/internal/qdrant"
	"github.com/lecorrr/cctv-platform/internal/search"
)

// scope is the cameras a search may touch: those asked for, or all that the user may see.
type scope struct {
	names map[uuid.UUID]string
	ids   []uuid.UUID
}

func (s *server) scopeOf(ctx context.Context, wanted *[]uuid.UUID) (scope, error) {
	visible, err := s.Store.VisibleCameras(ctx, callerFrom(ctx).user.ID)
	if err != nil {
		return scope{}, err
	}
	found := scope{names: make(map[uuid.UUID]string, len(visible))}
	for _, c := range visible {
		found.names[c.ID] = c.Name
		found.ids = append(found.ids, c.ID)
	}
	if wanted == nil {
		return found, nil
	}
	for _, id := range *wanted {
		if _, ok := found.names[id]; !ok {
			return scope{}, fmt.Errorf("%w: no camera %s", postgres.ErrNotFound, id)
		}
	}
	found.ids = *wanted
	return found, nil
}

func (s *server) SearchDetections(ctx context.Context, req operatorapi.SearchDetectionsRequestObject) (operatorapi.SearchDetectionsResponseObject, error) {
	body := *req.Body
	q := search.Query{From: body.From, To: body.To, Limit: limitOf(body.Limit), VehicleClasses: texts(body.VehicleClasses), Colours: texts(body.Colours)}
	if err := search.CheckRange(q.From, q.To); err != nil {
		return nil, err
	}
	if body.Cursor != nil {
		before, err := search.ParseCursor(*body.Cursor)
		if err != nil {
			return nil, err
		}
		q.Before = &before
	}
	var err error
	if q.Plate, err = plateQuery(body.Plate); err != nil {
		return nil, err
	}
	cameras, err := s.scopeOf(ctx, body.CameraIds)
	if err != nil {
		return nil, err
	}
	q.Cameras = cameras.ids

	details := audit.Details("from", q.From.UTC(), "to", q.To.UTC(), "cameras", len(q.Cameras), "plate", body.Plate,
		"vehicle_classes", q.VehicleClasses, "colours", q.Colours, "next_page", q.Before != nil)
	if err := s.auditSearch(ctx, audit.DetectionSearch, "", body.Reason, details); err != nil {
		return nil, err
	}
	found, err := s.Events.Search(ctx, q)
	if err != nil {
		return nil, err
	}
	answer := operatorapi.SearchDetections200JSONResponse{Items: make([]operatorapi.Detection, len(found))}
	for i, r := range found {
		answer.Items[i] = describeDetection(r, cameras)
	}
	if len(found) == q.Limit {
		answer.NextCursor = new(found[len(found)-1].Position().Cursor())
	}
	return answer, nil
}

func plateQuery(p *operatorapi.PlateQuery) (*search.PlateQuery, error) {
	if p == nil {
		return nil, nil
	}
	q := &search.PlateQuery{Match: search.PlateMatch(p.Match), MaxDistance: 1}
	if p.MaxDistance != nil {
		q.MaxDistance = *p.MaxDistance
	}
	var err error
	if q.Match == search.Pattern {
		q.Text, err = plate.LikePattern(p.Text)
	} else {
		q.Text, err = plate.Normalise(p.Text)
	}
	return q, err
}

func (s *server) SearchSimilarVehicles(ctx context.Context, req operatorapi.SearchSimilarVehiclesRequestObject) (operatorapi.SearchSimilarVehiclesResponseObject, error) {
	body := *req.Body
	if err := search.CheckRange(body.From, body.To); err != nil {
		return nil, err
	}
	cameras, err := s.scopeOf(ctx, body.CameraIds)
	if err != nil {
		return nil, err
	}
	like, err := s.Vectors.Find(ctx, body.DetectionId)
	if err != nil {
		return nil, err
	}
	if _, visible := cameras.names[like.CameraID]; !visible {
		// The same answer as for a detection that does not exist.
		return nil, qdrant.ErrNotFound
	}
	limit := 20
	if body.Limit != nil {
		limit = *body.Limit
	}
	details := audit.Details("from", body.From.UTC(), "to", body.To.UTC(), "cameras", len(cameras.ids))
	if err := s.auditSearch(ctx, audit.SimilarSearch, body.DetectionId.String(), body.Reason, details); err != nil {
		return nil, err
	}
	matches, err := s.Vectors.Similar(ctx, qdrant.Query{Like: like, Cameras: cameras.ids, From: body.From, To: body.To, Limit: limit})
	if err != nil {
		return nil, err
	}
	keys := make([]clickhouse.Key, len(matches))
	for i, m := range matches {
		keys[i] = clickhouse.Key{CameraID: m.CameraID, SeenAt: m.SeenAt, ID: m.ID}
	}
	found, err := s.Events.Get(ctx, keys)
	if err != nil {
		return nil, err
	}
	byID := make(map[uuid.UUID]search.Result, len(found))
	for _, r := range found {
		byID[r.ID] = r
	}
	answer := operatorapi.SearchSimilarVehicles200JSONResponse{Items: make([]operatorapi.SimilarVehicle, 0, len(matches))}
	for _, m := range matches {
		// The two indexes are a second apart at most, so a very fresh match can miss its row.
		if r, ok := byID[m.ID]; ok {
			answer.Items = append(answer.Items, operatorapi.SimilarVehicle{Detection: describeDetection(r, cameras), Score: m.Score})
		}
	}
	return answer, nil
}

// auditSearch comes before the search. If it cannot be recorded, it does not run.
func (s *server) auditSearch(ctx context.Context, action audit.Action, object, reason string, details []byte) error {
	c := callerFrom(ctx)
	return s.Store.RecordAudit(ctx, audit.Entry{
		Actor: c.user.Login, Action: action, Object: object, Reason: reason, Details: details, RemoteIP: c.remoteIP,
	})
}

func describeDetection(r search.Result, cameras scope) operatorapi.Detection {
	out := operatorapi.Detection{
		Id: r.ID, Camera: operatorapi.CameraRef{Id: r.CameraID, Name: cameras.names[r.CameraID]}, SeenAt: r.SeenAt.UTC(),
	}
	if r.Plate != nil {
		out.Plate = &operatorapi.FoundPlate{Text: r.Plate.Text, Confidence: r.Plate.Confidence, Distance: r.PlateDistance}
	}
	if r.VehicleClass != "" {
		out.VehicleClass = new(operatorapi.VehicleClass(r.VehicleClass))
	}
	if r.Colour != "" {
		out.Colour = new(operatorapi.Colour(r.Colour))
	}
	if r.SnapshotKey != "" {
		out.SnapshotKey = new(r.SnapshotKey)
	}
	return out
}

func texts[T ~string](values *[]T) []string {
	if values == nil {
		return nil
	}
	out := make([]string, len(*values))
	for i, v := range *values {
		out[i] = string(v)
	}
	return out
}
