// Package detection holds one vehicle seen by one camera, and its form on the event stream.
package detection

import (
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/google/uuid"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/lecorrr/cctv-platform/internal/gen/eventsv1"
)

const (
	// VectorSize is the length of an appearance vector, the same for every model in use.
	VectorSize = 256

	// A site that was cut off reports what it stored meanwhile.
	maxLate = 31 * 24 * time.Hour
	// The device's clock may run ahead by this much.
	maxEarly = 5 * time.Minute
)

var ErrInvalid = errors.New("invalid detection")

type Detection struct {
	ID         uuid.UUID
	CameraID   uuid.UUID
	DeviceID   uuid.UUID
	SeenAt     time.Time
	ReceivedAt time.Time
	// Nil when no plate was read.
	Plate *PlateRead
	// Empty when the device did not say.
	VehicleClass string
	Colour       string
	SnapshotKey  string
	// Nil when the device sent no vector.
	Appearance *Appearance
}

type PlateRead struct {
	Text       string
	Confidence float32
}

type Appearance struct {
	Model string
	// Unit length, so that the dot product of two vectors is their cosine similarity.
	Vector []float32
}

const (
	// Subjects covers the subjects of all detections.
	Subjects        = "detections.v1.>"
	VehicleSubjects = "detections.v1.vehicle.>"
)

func (d Detection) Subject() string { return "detections.v1.vehicle." + d.CameraID.String() }

// CheckTimes refuses a time that cannot be right. ClickHouse would take one far away as expired and drop the
// row without a word.
func (d Detection) CheckTimes() error {
	switch late := d.ReceivedAt.Sub(d.SeenAt); {
	case late > maxLate:
		return fmt.Errorf("%w: seen_at is more than %d days ago", ErrInvalid, int(maxLate.Hours()/24))
	case late < -maxEarly:
		return fmt.Errorf("%w: seen_at is in the future, check the device's clock", ErrInvalid)
	}
	return nil
}

func NewAppearance(model string, vector []float32) (*Appearance, error) {
	if model == "" {
		return nil, fmt.Errorf("%w: the appearance has no model", ErrInvalid)
	}
	if len(vector) != VectorSize {
		return nil, fmt.Errorf("%w: the appearance vector has %d values, expected %d", ErrInvalid, len(vector), VectorSize)
	}
	var sum float64
	for _, v := range vector {
		sum += float64(v) * float64(v)
	}
	length := math.Sqrt(sum)
	if math.IsNaN(length) || math.IsInf(length, 0) || length < 1e-6 {
		return nil, fmt.Errorf("%w: the appearance vector has no direction", ErrInvalid)
	}
	unit := make([]float32, VectorSize)
	for i, v := range vector {
		unit[i] = float32(float64(v) / length)
	}
	return &Appearance{Model: model, Vector: unit}, nil
}

func (d Detection) ToProto() *eventsv1.VehicleDetection {
	msg := &eventsv1.VehicleDetection{
		Id:           d.ID.String(),
		CameraId:     d.CameraID.String(),
		DeviceId:     d.DeviceID.String(),
		SeenAt:       timestamppb.New(d.SeenAt),
		ReceivedAt:   timestamppb.New(d.ReceivedAt),
		VehicleClass: eventsv1.VehicleClass(eventsv1.VehicleClass_value[classPrefix+strings.ToUpper(d.VehicleClass)]),
		Colour:       eventsv1.Colour(eventsv1.Colour_value[colourPrefix+strings.ToUpper(d.Colour)]),
		SnapshotKey:  d.SnapshotKey,
	}
	if d.Plate != nil {
		msg.Plate = &eventsv1.PlateRead{Text: d.Plate.Text, Confidence: d.Plate.Confidence}
	}
	if d.Appearance != nil {
		msg.Appearance = &eventsv1.Appearance{Model: d.Appearance.Model, Vector: d.Appearance.Vector}
	}
	return msg
}

func FromProto(msg *eventsv1.VehicleDetection) (Detection, error) {
	id, err := uuid.Parse(msg.GetId())
	if err != nil {
		return Detection{}, fmt.Errorf("%w: id: %w", ErrInvalid, err)
	}
	cameraID, err := uuid.Parse(msg.GetCameraId())
	if err != nil {
		return Detection{}, fmt.Errorf("%w: camera_id: %w", ErrInvalid, err)
	}
	deviceID, err := uuid.Parse(msg.GetDeviceId())
	if err != nil {
		return Detection{}, fmt.Errorf("%w: device_id: %w", ErrInvalid, err)
	}
	if err := errors.Join(msg.GetSeenAt().CheckValid(), msg.GetReceivedAt().CheckValid()); err != nil {
		return Detection{}, fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	d := Detection{
		ID:           id,
		CameraID:     cameraID,
		DeviceID:     deviceID,
		SeenAt:       msg.GetSeenAt().AsTime(),
		ReceivedAt:   msg.GetReceivedAt().AsTime(),
		VehicleClass: enumName(msg.GetVehicleClass().String(), classPrefix),
		Colour:       enumName(msg.GetColour().String(), colourPrefix),
		SnapshotKey:  msg.GetSnapshotKey(),
	}
	if err := d.CheckTimes(); err != nil {
		return Detection{}, err
	}
	if p := msg.GetPlate(); p != nil {
		d.Plate = &PlateRead{Text: p.GetText(), Confidence: p.GetConfidence()}
	}
	if a := msg.GetAppearance(); a != nil {
		if len(a.GetVector()) != VectorSize {
			return Detection{}, fmt.Errorf("%w: the appearance vector has %d values", ErrInvalid, len(a.GetVector()))
		}
		d.Appearance = &Appearance{Model: a.GetModel(), Vector: a.GetVector()}
	}
	return d, nil
}

const (
	classPrefix  = "VEHICLE_CLASS_"
	colourPrefix = "COLOUR_"
)

func VehicleClasses() []string { return enumNames(eventsv1.VehicleClass_name, classPrefix) }

func Colours() []string { return enumNames(eventsv1.Colour_name, colourPrefix) }

func enumNames(names map[int32]string, prefix string) []string {
	out := make([]string, 0, len(names)-1)
	for i := int32(1); i < int32(len(names)); i++ {
		out = append(out, enumName(names[i], prefix))
	}
	return out
}

func enumName(name, prefix string) string {
	name = strings.TrimPrefix(name, prefix)
	if name == "UNSPECIFIED" {
		return ""
	}
	return strings.ToLower(name)
}
