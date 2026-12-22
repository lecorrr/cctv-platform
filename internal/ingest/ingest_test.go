package ingest_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"

	"github.com/lecorrr/cctv-platform/internal/bus"
	"github.com/lecorrr/cctv-platform/internal/detection"
	"github.com/lecorrr/cctv-platform/internal/gen/eventsv1"
	"github.com/lecorrr/cctv-platform/internal/ingest"
	"github.com/lecorrr/cctv-platform/internal/postgres"
	"github.com/lecorrr/cctv-platform/internal/testenv"
)

const key = "device-key"

type fixture struct {
	nats    *testenv.NATS
	handler http.Handler
	camera  uuid.UUID
	devices atomic.Pointer[[]postgres.Device]
	loads   atomic.Int32
}

func (f *fixture) register(keys ...string) {
	devices := make([]postgres.Device, len(keys))
	for i, key := range keys {
		devices[i] = postgres.Device{ID: uuid.New(), KeyHash: sha256.Sum256([]byte(key)), Cameras: []uuid.UUID{f.camera}}
	}
	f.devices.Store(&devices)
}

func start(t *testing.T) *fixture {
	t.Helper()
	f := &fixture{nats: testenv.StartNATS(t), camera: uuid.New()}
	f.nats.Setup()
	f.register(key)
	devices := ingest.NewDevices(func(context.Context) ([]postgres.Device, error) {
		f.loads.Add(1)
		return *f.devices.Load(), nil
	}, testenv.Logger(t))
	go func() { _ = devices.Run(t.Context()) }()
	require.Eventually(t, func() bool { return devices.Ready(t.Context()) == nil }, 5*time.Second, 5*time.Millisecond)
	_, js := f.nats.Connect("ingest")
	f.handler = ingest.Handler(devices, js, testenv.Logger(t))
	return f
}

type object = map[string]any

func (f *fixture) detection(changes object) object {
	d := object{
		"id": uuid.NewString(), "camera_id": f.camera.String(), "seen_at": time.Now().Format(time.RFC3339Nano),
		"vehicle_class": "car", "colour": "red", "plate": object{"text": "аа 1234 вв", "confidence": 0.91},
	}
	for name, value := range changes {
		if value == nil {
			delete(d, name)
		} else {
			d[name] = value
		}
	}
	return d
}

func (f *fixture) report(t *testing.T, key string, body any) *httptest.ResponseRecorder {
	t.Helper()
	data, ok := body.([]byte)
	if !ok {
		var err error
		data, err = json.Marshal(body)
		require.NoError(t, err)
	}
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/detections", bytes.NewReader(data))
	req.Header.Set("Content-Type", "application/json")
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	rec := httptest.NewRecorder()
	f.handler.ServeHTTP(rec, req)
	return rec
}

func (f *fixture) stored(t *testing.T) []detection.Detection {
	t.Helper()
	_, js := f.nats.Connect("setup")
	stream, err := js.Stream(t.Context(), bus.Detections)
	require.NoError(t, err)
	var found []detection.Detection
	for seq := uint64(1); ; seq++ {
		msg, err := stream.GetMsg(t.Context(), seq)
		if errors.Is(err, jetstream.ErrMsgNotFound) {
			return found
		}
		require.NoError(t, err)
		var event eventsv1.VehicleDetection
		require.NoError(t, proto.Unmarshal(msg.Data, &event))
		d, err := detection.FromProto(&event)
		require.NoError(t, err)
		found = append(found, d)
	}
}

func encode(values ...float32) string {
	data := make([]byte, 0, 4*len(values))
	for _, v := range values {
		data = binary.LittleEndian.AppendUint32(data, math.Float32bits(v))
	}
	return base64.StdEncoding.EncodeToString(data)
}

func TestReport(t *testing.T) {
	f := start(t)
	vector := make([]float32, detection.VectorSize)
	vector[0] = 2
	full := f.detection(object{"appearance": object{"model": "reid-v1", "vector": encode(vector...)}, "snapshot_key": "a.jpg"})
	nonsense := f.detection(object{"plate": object{"text": "???", "confidence": 0.1}})
	body := object{"detections": []object{full, nonsense}}

	rec := f.report(t, key, body)
	require.Equal(t, http.StatusAccepted, rec.Code, rec.Body)
	assert.JSONEq(t, `{"accepted": 2, "rejected": []}`, rec.Body.String())
	rec = f.report(t, key, body)
	require.Equal(t, http.StatusAccepted, rec.Code, "a repeated report is fine")

	stored := f.stored(t)
	require.Len(t, stored, 2, "and is stored once")
	assert.Equal(t, full["id"], stored[0].ID.String())
	assert.Equal(t, &detection.PlateRead{Text: "AA1234BB", Confidence: 0.91}, stored[0].Plate)
	assert.InDelta(t, 1, stored[0].Appearance.Vector[0], 1e-6)
	assert.Nil(t, stored[1].Plate, "the vehicle is kept without the nonsense on its plate")
}

func TestBadDetectionsAreRejectedOneByOne(t *testing.T) {
	f := start(t)
	good := f.detection(nil)
	bad := map[string]object{
		"does not belong to this device": {"camera_id": uuid.NewString()},
		"id is empty":                    {"id": uuid.Nil.String()},
		"in the future":                  {"seen_at": time.Now().Add(time.Hour).Format(time.RFC3339)},
		"more than 31 days ago":          {"seen_at": time.Now().Add(-32 * 24 * time.Hour).Format(time.RFC3339)},
		`vehicle_class "tank"`:           {"vehicle_class": "tank"},
		`colour "ultraviolet"`:           {"colour": "ultraviolet"},
		"snapshot_key is longer":         {"snapshot_key": strings.Repeat("x", 201)},
		"plate.confidence":               {"plate": object{"text": "AA1234BB", "confidence": 1.5}},
		"has 4 bytes":                    {"appearance": object{"model": "m", "vector": encode(1)}},
		"no direction":                   {"appearance": object{"model": "m", "vector": encode(make([]float32, 256)...)}},
	}
	detections, reasons := []object{good}, []string{}
	for reason, change := range bad {
		detections, reasons = append(detections, f.detection(change)), append(reasons, reason)
	}
	rec := f.report(t, key, object{"detections": detections})
	require.Equal(t, http.StatusAccepted, rec.Code, rec.Body)
	var result struct {
		Accepted int
		Rejected []struct {
			Index  int
			Reason string
		}
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &result))
	assert.Equal(t, 1, result.Accepted)
	require.Len(t, result.Rejected, len(bad))
	for i, rejected := range result.Rejected {
		assert.Equal(t, i+1, rejected.Index)
		assert.Contains(t, rejected.Reason, reasons[i])
	}
	assert.Len(t, f.stored(t), 1)
}

func TestUnreadableRequests(t *testing.T) {
	f := start(t)
	tooMany := make([]object, 501)
	for i := range tooMany {
		tooMany[i] = f.detection(nil)
	}
	for name, body := range map[string]any{
		"not JSON":   []byte("{"),
		"wrong type": object{"detections": []object{f.detection(object{"seen_at": 17})}},
		"empty":      object{"detections": []object{}},
		"too many":   object{"detections": tooMany},
		"too large":  []byte(`{"detections":[{"snapshot_key":"` + strings.Repeat("x", 5<<20) + `"}]}`),
	} {
		t.Run(name, func(t *testing.T) {
			rec := f.report(t, key, body)
			assert.Equal(t, http.StatusBadRequest, rec.Code, rec.Body)
			assert.Equal(t, "application/problem+json", rec.Header().Get("Content-Type"))
		})
	}
	assert.Empty(t, f.stored(t))
}

func TestOnlyKnownDevicesReport(t *testing.T) {
	f := start(t)
	body := object{"detections": []object{f.detection(nil)}}
	for _, wrong := range []string{"", "another-key", key + "x"} {
		assert.Equal(t, http.StatusUnauthorized, f.report(t, wrong, body).Code, "%q", wrong)
	}
	assert.Empty(t, f.stored(t))
}

func TestADeviceReportsAsSoonAsItIsRegistered(t *testing.T) {
	f := start(t)
	body := object{"detections": []object{f.detection(nil)}}
	require.Equal(t, http.StatusUnauthorized, f.report(t, "new-key", body).Code)
	f.register(key, "new-key")
	assert.Equal(t, http.StatusAccepted, f.report(t, "new-key", body).Code)
}

func TestWrongKeysDoNotLoadTheDatabase(t *testing.T) {
	f := start(t)
	var wg sync.WaitGroup
	for i := range 200 {
		wg.Go(func() { assert.Equal(t, http.StatusUnauthorized, f.report(t, fmt.Sprint("wrong-", i), object{}).Code) })
	}
	wg.Wait()
	assert.LessOrEqual(t, f.loads.Load(), int32(3))
}

func TestNothingIsAcceptedThatIsNotStored(t *testing.T) {
	f := start(t)
	f.nats.Stop()
	body := object{"detections": []object{f.detection(nil)}}
	rec := f.report(t, key, body)
	assert.Equal(t, http.StatusServiceUnavailable, rec.Code, rec.Body)
	assert.Equal(t, "5", rec.Header().Get("Retry-After"))

	f.nats.Start()
	require.Eventually(t, func() bool { return f.report(t, key, body).Code == http.StatusAccepted }, 10*time.Second, 100*time.Millisecond)
	assert.Len(t, f.stored(t), 1)
}

func TestNotReadyBeforeTheDevicesAreLoaded(t *testing.T) {
	devices := ingest.NewDevices(func(context.Context) ([]postgres.Device, error) { return nil, errors.New("down") }, testenv.Logger(t))
	rec := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/detections", nil)
	req.Header.Set("Authorization", "Bearer "+key)
	ingest.Handler(devices, nil, testenv.Logger(t)).ServeHTTP(rec, req)
	assert.Equal(t, http.StatusServiceUnavailable, rec.Code)
}
