package sim

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"time"

	"github.com/lecorrr/cctv-platform/internal/detection"
	"github.com/lecorrr/cctv-platform/internal/gen/ingestapi"
)

// Reporter sends detections as a device does: it repeats a report until it is accepted.
type Reporter struct {
	URL    string
	Key    string
	Client *http.Client
}

var errTryAgain = errors.New("not accepted yet")

// Report returns how many detections were rejected. It gives up only with the context.
func (r *Reporter) Report(ctx context.Context, detections []detection.Detection) (int, error) {
	body := ingestapi.DetectionReport{Detections: make([]ingestapi.Detection, len(detections))}
	for i, d := range detections {
		body.Detections[i] = toAPI(d)
	}
	data, err := json.Marshal(body)
	if err != nil {
		return 0, err
	}
	for delay := 100 * time.Millisecond; ; delay = min(2*delay, 5*time.Second) {
		result, err := r.send(ctx, data)
		if err == nil {
			return len(result.Rejected), nil
		}
		if !errors.Is(err, errTryAgain) {
			return 0, err
		}
		select {
		case <-ctx.Done():
			return 0, err
		case <-time.After(delay):
		}
	}
}

func (r *Reporter) send(ctx context.Context, data []byte) (ingestapi.ReportResult, error) {
	var result ingestapi.ReportResult
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, r.URL+"/v1/detections", bytes.NewReader(data))
	if err != nil {
		return result, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+r.Key)
	resp, err := r.Client.Do(req)
	if err != nil {
		return result, fmt.Errorf("%w: %w", errTryAgain, err)
	}
	defer resp.Body.Close()
	answer, err := io.ReadAll(resp.Body)
	switch {
	case err != nil:
		return result, fmt.Errorf("%w: %w", errTryAgain, err)
	case resp.StatusCode >= http.StatusInternalServerError:
		return result, fmt.Errorf("%w: %s", errTryAgain, resp.Status)
	case resp.StatusCode != http.StatusAccepted:
		return result, fmt.Errorf("the report was refused: %s: %s", resp.Status, answer)
	}
	return result, json.Unmarshal(answer, &result)
}

func toAPI(d detection.Detection) ingestapi.Detection {
	out := ingestapi.Detection{
		Id: d.ID, CameraId: d.CameraID, SeenAt: d.SeenAt, SnapshotKey: &d.SnapshotKey,
		VehicleClass: new(ingestapi.DetectionVehicleClass(d.VehicleClass)), Colour: new(ingestapi.DetectionColour(d.Colour)),
	}
	if d.Plate != nil {
		out.Plate = &ingestapi.PlateRead{Text: d.Plate.Text, Confidence: d.Plate.Confidence}
	}
	if d.Appearance != nil {
		vector := make([]byte, 0, 4*len(d.Appearance.Vector))
		for _, v := range d.Appearance.Vector {
			vector = binary.LittleEndian.AppendUint32(vector, math.Float32bits(v))
		}
		out.Appearance = &ingestapi.Appearance{Model: d.Appearance.Model, Vector: vector}
	}
	return out
}
