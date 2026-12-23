package exchange

import (
	"errors"
	"fmt"
	"strings"

	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/lecorrr/cctv-platform/internal/detection"
	"github.com/lecorrr/cctv-platform/internal/gen/eventsv1"
	"github.com/lecorrr/cctv-platform/internal/gen/exchangev1"
	"github.com/lecorrr/cctv-platform/internal/search"
)

const (
	// MaxResults is how many detections a site returns to its centre for one search.
	MaxResults = 100
	// A search needs a reason, the same as one at the site itself.
	shortestReason = 10
)

// QueryFromProto checks a search of the centre as if a user of the site had asked. The cameras are for the site to add.
func QueryFromProto(msg *exchangev1.SearchRequest) (search.Query, error) {
	var p parser
	q := search.Query{
		From: p.time("from", msg.GetFrom()), To: p.time("to", msg.GetTo()), Limit: int(msg.GetLimit()),
		VehicleClasses: msg.GetVehicleClasses(), Colours: msg.GetColours(),
	}
	if p.err != nil {
		return q, p.err
	}
	if msg.GetAskedBy() == "" || len([]rune(strings.TrimSpace(msg.GetReason()))) < shortestReason {
		return q, errors.New("a search needs somebody who asks and a reason")
	}
	if q.Limit < 1 || q.Limit > MaxResults {
		return q, fmt.Errorf("limit: %d is not between 1 and %d", q.Limit, MaxResults)
	}
	if err := search.CheckRange(q.From, q.To); err != nil {
		return q, err
	}
	var err error
	if plate := msg.GetPlate(); plate != nil {
		q.Plate, err = search.NewPlateQuery(plate.GetText(), search.PlateMatch(plate.GetMatch()), int(plate.GetMaxDistance()))
	}
	return q, err
}

func ResultToProto(r search.Result, cameraName string) *exchangev1.SiteDetection {
	msg := &exchangev1.SiteDetection{
		Id: r.ID.String(), CameraId: r.CameraID.String(), CameraName: cameraName, SeenAt: timestamppb.New(r.SeenAt),
		VehicleClass: r.VehicleClass, Colour: r.Colour,
	}
	if r.Plate != nil {
		msg.Plate = &eventsv1.PlateRead{Text: r.Plate.Text, Confidence: r.Plate.Confidence}
	}
	if r.PlateDistance != nil {
		msg.PlateDistance = new(int32(*r.PlateDistance))
	}
	return msg
}

// ResultFromProto also returns the name that the camera has at its site.
func ResultFromProto(msg *exchangev1.SiteDetection) (r search.Result, cameraName string, err error) {
	var p parser
	r.Detection = detection.Detection{
		ID: p.id("id", msg.GetId()), CameraID: p.id("camera_id", msg.GetCameraId()), SeenAt: p.time("seen_at", msg.GetSeenAt()),
		VehicleClass: msg.GetVehicleClass(), Colour: msg.GetColour(),
	}
	if msg.GetPlate() != nil {
		r.Plate = &detection.PlateRead{Text: msg.GetPlate().GetText(), Confidence: msg.GetPlate().GetConfidence()}
	}
	if msg.PlateDistance != nil {
		r.PlateDistance = new(int(msg.GetPlateDistance()))
	}
	return r, msg.GetCameraName(), p.err
}
