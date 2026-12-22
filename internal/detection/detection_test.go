package detection_test

import (
	"math"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"

	"github.com/lecorrr/cctv-platform/internal/detection"
	"github.com/lecorrr/cctv-platform/internal/gen/eventsv1"
)

func full(t *testing.T) detection.Detection {
	t.Helper()
	vector := make([]float32, detection.VectorSize)
	vector[3], vector[4] = 3, 4
	appearance, err := detection.NewAppearance("reid-v1", vector)
	require.NoError(t, err)
	seen := time.Date(2026, 12, 1, 8, 30, 0, 123_000_000, time.UTC)
	return detection.Detection{
		ID: uuid.New(), CameraID: uuid.New(), DeviceID: uuid.New(), SeenAt: seen, ReceivedAt: seen.Add(time.Second),
		Plate:        &detection.PlateRead{Text: "AA1234BB", Confidence: 0.93},
		VehicleClass: "truck", Colour: "grey", SnapshotKey: "2026/12/01/a.jpg", Appearance: appearance,
	}
}

func TestSurvivesTheStream(t *testing.T) {
	bare := full(t)
	bare.Plate, bare.Appearance, bare.VehicleClass, bare.Colour, bare.SnapshotKey = nil, nil, "", "", ""
	for name, want := range map[string]detection.Detection{"full": full(t), "bare": bare} {
		t.Run(name, func(t *testing.T) {
			data, err := proto.Marshal(want.ToProto())
			require.NoError(t, err)
			var msg eventsv1.VehicleDetection
			require.NoError(t, proto.Unmarshal(data, &msg))
			got, err := detection.FromProto(&msg)
			require.NoError(t, err)
			assert.Equal(t, want, got)
		})
	}
}

func TestEveryClassAndColourSurvivesTheStream(t *testing.T) {
	d := full(t)
	for _, class := range detection.VehicleClasses() {
		d.VehicleClass = class
		got, err := detection.FromProto(d.ToProto())
		require.NoError(t, err)
		assert.Equal(t, class, got.VehicleClass)
	}
	for _, colour := range detection.Colours() {
		d.Colour = colour
		got, err := detection.FromProto(d.ToProto())
		require.NoError(t, err)
		assert.Equal(t, colour, got.Colour)
	}
}

func TestFromProtoRefusesBrokenMessages(t *testing.T) {
	for name, spoil := range map[string]func(*eventsv1.VehicleDetection){
		"no id":         func(m *eventsv1.VehicleDetection) { m.Id = "" },
		"bad camera":    func(m *eventsv1.VehicleDetection) { m.CameraId = "camera 7" },
		"no device":     func(m *eventsv1.VehicleDetection) { m.DeviceId = "" },
		"no time":       func(m *eventsv1.VehicleDetection) { m.SeenAt = nil },
		"short vector":  func(m *eventsv1.VehicleDetection) { m.Appearance.Vector = m.Appearance.Vector[:12] },
		"empty message": func(m *eventsv1.VehicleDetection) { proto.Reset(m) },
	} {
		msg := full(t).ToProto()
		spoil(msg)
		_, err := detection.FromProto(msg)
		assert.ErrorIs(t, err, detection.ErrInvalid, name)
	}
}

func TestCheckTimes(t *testing.T) {
	d := full(t)
	received := d.ReceivedAt
	for _, seen := range []time.Time{received, received.Add(-31 * 24 * time.Hour), received.Add(5 * time.Minute)} {
		d.SeenAt = seen
		_, err := detection.FromProto(d.ToProto())
		require.NoError(t, err, seen)
	}
	for _, seen := range []time.Time{
		received.Add(-31*24*time.Hour - time.Second), received.Add(5*time.Minute + time.Second),
		time.Date(1970, 1, 1, 0, 0, 0, 0, time.UTC), time.Date(2400, 1, 1, 0, 0, 0, 0, time.UTC),
	} {
		d.SeenAt = seen
		_, err := detection.FromProto(d.ToProto())
		assert.ErrorIs(t, err, detection.ErrInvalid, seen)
	}
}

func TestNewAppearanceScalesToUnitLength(t *testing.T) {
	a := full(t).Appearance
	assert.InDelta(t, 0.6, a.Vector[3], 1e-6)
	assert.InDelta(t, 0.8, a.Vector[4], 1e-6)
}

func TestNewAppearanceRefusesVectorsWithoutDirection(t *testing.T) {
	ones := func() []float32 {
		v := make([]float32, detection.VectorSize)
		for i := range v {
			v[i] = 1
		}
		return v
	}
	nan, inf := ones(), ones()
	nan[0], inf[0] = float32(math.NaN()), float32(math.Inf(1))
	for name, vector := range map[string][]float32{
		"zeros": make([]float32, detection.VectorSize), "nan": nan, "infinite": inf, "short": ones()[:255], "missing": nil,
	} {
		_, err := detection.NewAppearance("reid-v1", vector)
		require.ErrorIs(t, err, detection.ErrInvalid, name)
	}
	_, err := detection.NewAppearance("", ones())
	require.ErrorIs(t, err, detection.ErrInvalid)
}
