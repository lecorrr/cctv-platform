// Package ingest takes reports from devices and puts them on the event stream.
package ingest

import (
	"context"
	"encoding/binary"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
	"google.golang.org/protobuf/proto"

	"github.com/lecorrr/cctv-platform/internal/bus"
	"github.com/lecorrr/cctv-platform/internal/detection"
	"github.com/lecorrr/cctv-platform/internal/gen/ingestapi"
	"github.com/lecorrr/cctv-platform/internal/plate"
	"github.com/lecorrr/cctv-platform/internal/service"
)

const (
	maxDetections     = 500
	maxBody           = 4 << 20
	maxSnapshotKey    = 200
	publishTimeout    = 5 * time.Second
	retryAfterSeconds = 5
)

var (
	reported = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "ingest_detections_total", Help: "Reported detections, by result: accepted or rejected.",
	}, []string{"result"})
	unreadable = promauto.NewCounter(prometheus.CounterOpts{
		Name: "ingest_plates_ignored_total", Help: "Plate reads that cannot be a plate. The detection is kept without them.",
	})
	publishSeconds = promauto.NewHistogram(prometheus.HistogramOpts{
		Name: "ingest_publish_seconds", Help: "Time until the stream confirmed a report.", Buckets: prometheus.ExponentialBuckets(0.001, 2, 13),
	})
)

type server struct {
	stream jetstream.JetStream
	log    *slog.Logger
	now    func() time.Time
}

type deviceKey struct{}

// Handler serves the ingest API.
func Handler(devices *Devices, stream jetstream.JetStream, log *slog.Logger) http.Handler {
	s := &server{stream: stream, log: log, now: time.Now}
	api := ingestapi.HandlerWithOptions(ingestapi.NewStrictHandlerWithOptions(s, nil, ingestapi.StrictHTTPServerOptions{
		RequestErrorHandlerFunc: func(w http.ResponseWriter, _ *http.Request, err error) {
			service.NewProblem(http.StatusBadRequest, err.Error()).Write(w)
		},
		ResponseErrorHandlerFunc: func(w http.ResponseWriter, _ *http.Request, err error) {
			log.Error("cannot answer a report", "error", err)
			service.NewProblem(http.StatusInternalServerError, "").Write(w)
		},
	}), ingestapi.StdHTTPServerOptions{})

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !ok {
			service.NewProblem(http.StatusUnauthorized, "the device key is missing").Write(w)
			return
		}
		if err := devices.Ready(r.Context()); err != nil {
			unavailable(w, err.Error())
			return
		}
		d, ok := devices.find(r.Context(), key)
		if !ok {
			service.NewProblem(http.StatusUnauthorized, "the device key is unknown or revoked").Write(w)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, maxBody)
		api.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), deviceKey{}, d)))
	})
}

func unavailable(w http.ResponseWriter, detail string) {
	w.Header().Set("Retry-After", fmt.Sprint(retryAfterSeconds))
	service.NewProblem(http.StatusServiceUnavailable, detail).Write(w)
}

func (s *server) ReportDetections(ctx context.Context, req ingestapi.ReportDetectionsRequestObject) (ingestapi.ReportDetectionsResponseObject, error) {
	if req.Body == nil || len(req.Body.Detections) == 0 || len(req.Body.Detections) > maxDetections {
		return ingestapi.ReportDetections400ApplicationProblemPlusJSONResponse{
			Title: http.StatusText(http.StatusBadRequest), Status: http.StatusBadRequest,
			Detail: new(fmt.Sprintf("a report has 1 to %d detections", maxDetections)),
		}, nil
	}
	from := ctx.Value(deviceKey{}).(device)
	result := ingestapi.ReportResult{Rejected: []ingestapi.Rejection{}}
	messages := make([]bus.Message, 0, len(req.Body.Detections))
	receivedAt := s.now().UTC()
	for i, item := range req.Body.Detections {
		d, err := parse(item, from, receivedAt)
		if err != nil {
			result.Rejected = append(result.Rejected, ingestapi.Rejection{Index: i, Reason: err.Error()})
			continue
		}
		data, err := proto.Marshal(d.ToProto())
		if err != nil {
			return nil, fmt.Errorf("encode detection: %w", err)
		}
		messages = append(messages, bus.Message{Subject: d.Subject(), ID: d.ID.String(), Data: data})
	}

	start := time.Now()
	publishCtx, cancel := context.WithTimeout(ctx, publishTimeout)
	defer cancel()
	if err := bus.Publish(publishCtx, s.stream, messages); err != nil {
		s.log.Error("a report was not stored, the device will send it again", "device", from.id, "error", err)
		return ingestapi.ReportDetections503ApplicationProblemPlusJSONResponse{
			Body: ingestapi.Problem{
				Title: http.StatusText(http.StatusServiceUnavailable), Status: http.StatusServiceUnavailable,
				Detail: new("the event stream did not confirm the report, send it again"),
			},
			Headers: ingestapi.ReportDetections503ResponseHeaders{RetryAfter: new(retryAfterSeconds)},
		}, nil
	}
	publishSeconds.Observe(time.Since(start).Seconds())
	reported.WithLabelValues("accepted").Add(float64(len(messages)))
	reported.WithLabelValues("rejected").Add(float64(len(result.Rejected)))
	result.Accepted = len(messages)
	return ingestapi.ReportDetections202JSONResponse(result), nil
}

func parse(item ingestapi.Detection, from device, receivedAt time.Time) (detection.Detection, error) {
	if item.Id == uuid.Nil {
		return detection.Detection{}, fmt.Errorf("id is empty")
	}
	if _, ok := from.cameras[item.CameraId]; !ok {
		return detection.Detection{}, fmt.Errorf("camera %s does not belong to this device", item.CameraId)
	}
	d := detection.Detection{
		ID: item.Id, CameraID: item.CameraId, DeviceID: from.id,
		// The databases keep milliseconds. Cutting here gives every store the same time.
		SeenAt: item.SeenAt.UTC().Truncate(time.Millisecond), ReceivedAt: receivedAt.Truncate(time.Millisecond),
	}
	if err := d.CheckTimes(); err != nil {
		return detection.Detection{}, err
	}
	if item.VehicleClass != nil {
		if !item.VehicleClass.Valid() {
			return detection.Detection{}, fmt.Errorf("vehicle_class %q is unknown", *item.VehicleClass)
		}
		d.VehicleClass = string(*item.VehicleClass)
	}
	if item.Colour != nil {
		if !item.Colour.Valid() {
			return detection.Detection{}, fmt.Errorf("colour %q is unknown", *item.Colour)
		}
		d.Colour = string(*item.Colour)
	}
	if item.SnapshotKey != nil {
		if len(*item.SnapshotKey) > maxSnapshotKey {
			return detection.Detection{}, fmt.Errorf("snapshot_key is longer than %d characters", maxSnapshotKey)
		}
		d.SnapshotKey = *item.SnapshotKey
	}
	if item.Plate != nil {
		if item.Plate.Confidence < 0 || item.Plate.Confidence > 1 {
			return detection.Detection{}, fmt.Errorf("plate.confidence is not between 0 and 1")
		}
		if text, err := plate.Normalise(item.Plate.Text); err != nil {
			// The vehicle was there even if the reader saw nonsense on its plate.
			unreadable.Inc()
		} else {
			d.Plate = &detection.PlateRead{Text: text, Confidence: item.Plate.Confidence}
		}
	}
	if item.Appearance != nil {
		vector, err := parseVector(item.Appearance.Vector)
		if err != nil {
			return detection.Detection{}, err
		}
		if d.Appearance, err = detection.NewAppearance(item.Appearance.Model, vector); err != nil {
			return detection.Detection{}, err
		}
	}
	return d, nil
}

func parseVector(data []byte) ([]float32, error) {
	if len(data) != 4*detection.VectorSize {
		return nil, fmt.Errorf("appearance.vector has %d bytes, expected %d", len(data), 4*detection.VectorSize)
	}
	vector := make([]float32, detection.VectorSize)
	for i := range vector {
		vector[i] = math.Float32frombits(binary.LittleEndian.Uint32(data[4*i:]))
	}
	return vector, nil
}
