//go:build integration

package e2e

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lecorrr/cctv-platform/internal/detection"
	"github.com/lecorrr/cctv-platform/internal/sim"
	"github.com/lecorrr/cctv-platform/internal/video"
)

func TestAnAlertKeepsItsVideo(t *testing.T) {
	p := build(t)
	p.ctl("", "setup")
	key, ids := p.addDevice("gate=north", "yard=south")
	p.ctl("test\n", "camera", "connect", "-camera", "gate", "-rtsp", "rtsp://127.0.0.1:8554/camera", "-user", "camera")
	p.media.ForgetLater(t, ids["gate"])
	for _, name := range []string{"ingest", "alerter", "recorder", "api"} {
		p.start(name)
	}
	token := p.signIn()
	require.EventuallyWithT(t, func(c *assert.CollectT) {
		for _, item := range p.call(token, "GET", "/v1/cameras", nil)["items"].([]any) {
			camera := item.(map[string]any)
			if camera["name"] == "yard" {
				assert.NotContains(c, camera, "video")
				continue
			}
			state := camera["video"].(map[string]any)
			since, err := time.Parse(time.RFC3339, state["since"].(string))
			assert.NoError(c, err)
			assert.Equal(c, "recording", state["state"])
			assert.Greater(c, time.Since(since), 12*time.Second, "an alert needs what was recorded before it")
		}
	}, 40*time.Second, 200*time.Millisecond)

	const plate = "AA1234BB"
	p.call(token, "POST", "/v1/watch-entries", map[string]string{"plate": plate, "reason": "stolen, case 17-2026", "priority": "high"})
	time.Sleep(300 * time.Millisecond) // the alerter reloads the list within milliseconds
	seen := time.Now().UTC().Truncate(time.Millisecond)
	var batch []detection.Detection
	for _, camera := range []string{"gate", "yard"} {
		d, _ := sim.NewWorld(1, 1, []uuid.UUID{ids[camera]}).Next(seen, true)
		d.Plate = &detection.PlateRead{Text: plate, Confidence: 0.95}
		batch = append(batch, d)
	}
	rejected, err := p.reporter(key).Report(t.Context(), batch)
	require.NoError(t, err)
	require.Zero(t, rejected)

	// alert returns the alert at a camera as it is now.
	alert := func(camera string) (id string, state map[string]any) {
		for _, item := range p.call(token, "GET", "/v1/alerts", nil)["items"].([]any) {
			if a := item.(map[string]any); a["camera"].(map[string]any)["name"] == camera {
				state, _ = a["video"].(map[string]any)
				return a["id"].(string), state
			}
		}
		return "", nil
	}
	require.Eventually(t, func() bool { _, state := alert("gate"); return state != nil }, 10*time.Second, 50*time.Millisecond)
	id, state := alert("gate")
	assert.Equal(t, "pending", state["state"])
	p.kill("recorder")
	time.Sleep(2 * time.Second)
	p.start("recorder")
	require.Eventually(t, func() bool { _, state = alert("gate"); return state["state"] != "pending" }, 70*time.Second, 200*time.Millisecond)
	require.Equal(t, "stored", state["state"])
	other, none := alert("yard")
	assert.NotEmpty(t, other)
	assert.Nil(t, none, "a camera without video")

	got := p.fetch(token, "GET", "/v1/alerts/"+id+"/video", nil)
	hash := fmt.Sprintf("%x", sha256.Sum256(got))
	assert.Equal(t, hash, state["sha256"])
	length, err := video.CheckMP4(bytes.NewReader(got), int64(len(got)))
	require.NoError(t, err)
	from, err := time.Parse(time.RFC3339, state["starts_at"].(string))
	require.NoError(t, err)
	to, err := time.Parse(time.RFC3339, state["ends_at"].(string))
	require.NoError(t, err)
	assert.WithinDuration(t, seen.Add(-10*time.Second), from, 0)
	assert.WithinDuration(t, seen.Add(20*time.Second), to, 200*time.Millisecond)
	assert.InDelta(t, 30, length.Seconds(), 0.2)

	played := p.fetch(token, "POST", "/v1/cameras/"+ids["gate"].String()+"/recordings/playback", map[string]any{"from": seen, "seconds": 5, "reason": "case 17-2026, stolen car"})
	length, err = video.CheckMP4(bytes.NewReader(played), int64(len(played)))
	require.NoError(t, err)
	assert.InDelta(t, 5, length.Seconds(), 0.2)

	assert.Contains(t, p.ctl("", "videos", "verify"), "1 videos, all as they were stored")
	assert.Contains(t, p.ctl("", "audit", "verify"), "the chain is intact")
	file := filepath.Join(p.videos, from.Format(time.DateOnly), id+".mp4")
	got[len(got)-1]++
	require.NoError(t, os.WriteFile(file, got, 0o600))
	out, err := p.tryCtl("", "videos", "verify")
	require.Error(t, err)
	assert.Contains(t, out, "was changed")

	p.ctl("", "camera", "disconnect", "-camera", "gate")
	require.Eventually(t, func() bool {
		recorded, err := p.media.Control().Cameras(t.Context())
		return err == nil && !recorded[ids["gate"].String()]
	}, 15*time.Second, 200*time.Millisecond, "the server forgets the camera")
	p.stop()
}
