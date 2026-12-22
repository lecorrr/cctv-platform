//go:build integration

package operator_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/getkin/kin-openapi/openapi3filter"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lecorrr/cctv-platform/internal/alert"
	"github.com/lecorrr/cctv-platform/internal/mediamtx"
	"github.com/lecorrr/cctv-platform/internal/postgres"
	"github.com/lecorrr/cctv-platform/internal/videofiles"
)

func init() { openapi3filter.RegisterBodyDecoder("video/mp4", openapi3filter.FileBodyDecoder) }

// clip is the smallest file that passes for a video of 30 seconds.
func clip() []byte {
	box := func(kind string, body []byte) []byte {
		return append(append(binary.BigEndian.AppendUint32(nil, uint32(8+len(body))), kind...), body...)
	}
	header := make([]byte, 100)
	binary.BigEndian.PutUint32(header[12:], 1)
	binary.BigEndian.PutUint32(header[16:], 30)
	return append(box("moov", box("mvhd", header)), box("mdat", bytes.Repeat([]byte("pictures"), 1<<16))...)
}

// recordings plays the recording server. It has the last hour of the north camera.
type recordings struct {
	*httptest.Server
	north  uuid.UUID
	from   time.Time
	asked  []url.Values
	breaks bool
}

func (i *installation) withRecordings() *recordings {
	i.t.Helper()
	r := &recordings{north: i.north, from: time.Now().Add(-time.Hour).Truncate(time.Second)}
	r.Server = httptest.NewServer(r)
	i.t.Cleanup(r.Close)
	i.deps.Recordings = mediamtx.NewRecordings(r.URL, mediamtx.Access{})
	i.serve()
	return r
}

func (r *recordings) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	query := req.URL.Query()
	from, _ := time.Parse(time.RFC3339Nano, query.Get("start"))
	if query.Get("path") != r.north.String() || from.Add(time.Hour).Before(r.from) {
		http.Error(w, `{"error":"no recording segments found"}`, http.StatusNotFound)
		return
	}
	if req.URL.Path == "/list" {
		_ = json.NewEncoder(w).Encode([]object{{"start": r.from, "duration": 1800.5}, {"start": r.from.Add(31 * time.Minute), "duration": 1740}})
		return
	}
	r.asked = append(r.asked, query)
	_, _ = w.Write(clip())
	if r.breaks {
		_ = http.NewResponseController(w).Flush()
		panic(http.ErrAbortHandler)
	}
}

func (i *installation) connect(camera string) {
	i.t.Helper()
	require.NoError(i.t, i.owner.ConnectStream(i.t.Context(), "setup", camera, "rtsp://camera", func(uuid.UUID) []byte { return []byte("sealed") }))
	require.NoError(i.t, i.db.Exec(`UPDATE camera_streams SET connected_at = now() - interval '1 day'`))
}

// watch asks for a video and returns it, or the status and nothing.
func (i *installation) watch(token, method, path string, body any) (status int, video []byte, err error) {
	i.t.Helper()
	status, header, video, err := i.send(token, method, path, body)
	if status != http.StatusOK {
		return status, nil, err
	}
	assert.Equal(i.t, "video/mp4", header.Get("Content-Type"))
	return status, video, err
}

func (i *installation) recorded(query string) []object {
	i.t.Helper()
	_, log := i.call(i.signIn("auditor"), "GET", "/v1/audit-records?"+query, nil)
	return items(log)
}

func playback(from time.Time) object {
	return object{"from": from, "seconds": 90, "reason": "case 17-2026, stolen car"}
}

func TestCamerasTellHowTheyAre(t *testing.T) {
	i := install(t)
	operator := i.signIn("operator")
	camera := func() any {
		_, list := i.call(operator, "GET", "/v1/cameras", nil)
		require.Len(t, items(list), 1)
		return items(list)[0]["video"]
	}
	state := func() any { return camera().(object)["state"] }
	assert.Nil(t, camera(), "the camera only reports detections")
	i.connect("north 1")
	assert.Equal(t, "unknown", state(), "nobody has looked yet")

	recorder := i.db.Store("cctv_recorder")
	since := time.Now().Add(-time.Hour).UTC().Truncate(time.Second)
	require.NoError(t, recorder.SaveStreamStates(t.Context(), []postgres.StreamState{{CameraID: i.north, Online: true, Since: since}}))
	assert.Equal(t, object{"state": "recording", "since": since.Format(time.RFC3339)}, camera())
	require.NoError(t, i.db.Exec(`UPDATE camera_streams SET checked_at = now() - interval '10 minutes'`))
	assert.Equal(t, "unknown", state(), "the recorder itself is away")
	require.NoError(t, recorder.SaveStreamStates(t.Context(), []postgres.StreamState{{CameraID: i.north, Problem: "connection refused"}}))
	assert.Equal(t, "offline", state())
}

func TestRecordings(t *testing.T) {
	i := install(t)
	server := i.withRecordings()
	i.connect("north 1")
	analyst := i.signIn("analyst")
	path := "/v1/cameras/" + i.north.String() + "/recordings"
	between := func(from, to time.Time) string {
		return "?" + url.Values{"from": {from.Format(time.RFC3339)}, "to": {to.Format(time.RFC3339)}}.Encode()
	}

	status, list := i.call(analyst, "GET", path+between(server.from, time.Now()), nil)
	require.Equal(t, http.StatusOK, status, list)
	require.Len(t, items(list), 2)
	assert.Equal(t, server.from.UTC().Format(time.RFC3339), items(list)[0]["starts_at"])
	assert.Equal(t, server.from.Add(1800500*time.Millisecond).UTC().Format(time.RFC3339Nano), items(list)[0]["ends_at"])
	status, list = i.call(analyst, "GET", path+between(server.from.AddDate(0, 0, -7), server.from.AddDate(0, 0, -6)), nil)
	assert.Equal(t, http.StatusOK, status)
	assert.Empty(t, items(list), "nothing was recorded then")
	status, _ = i.call(analyst, "GET", path+between(time.Now(), server.from), nil)
	assert.Equal(t, http.StatusBadRequest, status)

	from := server.from.Add(10*time.Minute + 250*time.Millisecond).UTC()
	status, got, err := i.watch(analyst, "POST", path+"/playback", playback(from))
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, status)
	assert.Equal(t, clip(), got)
	require.Len(t, server.asked, 1)
	assert.Equal(t, from.Format(time.RFC3339Nano), server.asked[0].Get("start"))
	assert.Equal(t, "90.000", server.asked[0].Get("duration"))
	records := i.recorded("action=recording.play")
	require.Len(t, records, 1)
	assert.Equal(t, "analyst", records[0]["actor"])
	assert.Equal(t, i.north.String(), records[0]["object"])
	assert.Equal(t, "case 17-2026, stolen car", records[0]["reason"])
	assert.Equal(t, object{"from": from.Format(time.RFC3339Nano), "to": from.Add(90 * time.Second).Format(time.RFC3339Nano)}, records[0]["details"])

	status, _, _ = i.watch(analyst, "POST", path+"/playback", playback(server.from.AddDate(0, 0, -7)))
	assert.Equal(t, http.StatusNotFound, status, "nothing was recorded then")
	for name, changes := range map[string]object{
		"without a reason": {"reason": "test"}, "for an hour": {"seconds": 3600}, "for no time": {"seconds": 0}, "with a field of its own": {"speed": 2},
	} {
		body := playback(from)
		maps.Copy(body, changes)
		status, _, _ := i.watch(analyst, "POST", path+"/playback", body)
		assert.Equal(t, http.StatusBadRequest, status, name)
	}
}

func TestNothingIsPlayedWithoutAnAuditRecord(t *testing.T) {
	i := install(t)
	server := i.withRecordings()
	id, _ := i.storeVideo()
	i.connect("north 1")
	supervisor := i.signIn("supervisor")
	require.NoError(t, i.db.Exec(`REVOKE INSERT ON audit_records FROM cctv_api`))
	status, _, _ := i.watch(supervisor, "POST", "/v1/cameras/"+i.north.String()+"/recordings/playback", playback(server.from))
	assert.Equal(t, http.StatusInternalServerError, status)
	assert.Empty(t, server.asked)
	status, _, _ = i.watch(supervisor, "GET", "/v1/alerts/"+id+"/video", nil)
	assert.Equal(t, http.StatusInternalServerError, status)
}

func TestTheRecordingServerIsAway(t *testing.T) {
	i := install(t)
	server := i.withRecordings()
	i.connect("north 1")
	analyst := i.signIn("analyst")
	path := "/v1/cameras/" + i.north.String() + "/recordings/playback"
	server.breaks = true
	status, _, err := i.watch(analyst, "POST", path, playback(server.from))
	assert.Equal(t, http.StatusOK, status)
	require.ErrorIs(t, err, io.ErrUnexpectedEOF, "a video that broke off must not look whole")

	server.Close()
	status, answer := i.call(analyst, "POST", path, playback(server.from))
	assert.Equal(t, http.StatusServiceUnavailable, status)
	assert.Contains(t, answer["detail"], "recordings")
}

// storeVideo raises an alert at the north camera and stores its video.
func (i *installation) storeVideo() (alertID, file string) {
	i.t.Helper()
	i.connect("north 1")
	supervisor := i.signIn("supervisor")
	i.raiseAlert(supervisor, "AA1234BB", i.north)
	_, list := i.call(supervisor, "GET", "/v1/alerts", nil)
	id := uuid.MustParse(items(list)[0]["id"].(string))
	seen := time.Now().Add(-time.Minute)
	recorder := i.db.Store("cctv_recorder")
	require.NoError(i.t, recorder.PlanVideos(i.t.Context(), []alert.Raised{{ID: id, CameraID: i.north, SeenAt: seen}}))

	folder := i.t.TempDir()
	files, err := videofiles.Open(folder)
	require.NoError(i.t, err)
	name := videofiles.Name(id, seen)
	saved, err := files.Save(name, bytes.NewReader(clip()))
	require.NoError(i.t, err)
	require.NoError(i.t, recorder.FinishVideo(i.t.Context(), alert.Video{
		AlertID: id, CameraID: i.north, State: alert.VideoStored, From: seen.Add(-10 * time.Second), To: seen.Add(20 * time.Second), File: name, Size: saved.Size, SHA256: saved.SHA256,
	}))
	i.deps.Videos = files
	i.serve()
	return id.String(), folder + "/" + name
}

func TestTheVideoOfAnAlert(t *testing.T) {
	i := install(t)
	i.withRecordings()
	events, _ := i.follow(i.signIn("petro"), "")
	id, file := i.storeVideo()
	operator := i.signIn("operator")
	_, a := i.call(operator, "GET", "/v1/alerts/"+id, nil)
	hash := fmt.Sprintf("%x", sha256.Sum256(clip()))
	assert.Equal(t, "stored", a["video"].(object)["state"])
	assert.Equal(t, hash, a["video"].(object)["sha256"])
	assert.EqualValues(t, len(clip()), a["video"].(object)["size"])

	status, got, err := i.watch(operator, "GET", "/v1/alerts/"+id+"/video", nil)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, status)
	assert.Equal(t, clip(), got)
	records := i.recorded("action=alert.video_view")
	require.Len(t, records, 1)
	assert.Equal(t, "operator", records[0]["actor"])
	assert.Equal(t, id, records[0]["object"])

	require.NoError(t, os.Truncate(file, 100))
	_, _, err = i.watch(operator, "GET", "/v1/alerts/"+id+"/video", nil)
	require.ErrorIs(t, err, io.ErrUnexpectedEOF, "a part of the file is gone, and whoever watches notices")
	require.NoError(t, os.Remove(file))
	status, answer := i.call(operator, "GET", "/v1/alerts/"+id+"/video", nil)
	assert.Equal(t, http.StatusInternalServerError, status, answer)
	assert.Empty(t, answer["detail"], "where the files are is nobody's business")

	i.raiseAlert(i.signIn("supervisor"), "KA0001AA", i.north)
	_, list := i.call(operator, "GET", "/v1/alerts", nil)
	status, _ = i.call(operator, "GET", "/v1/alerts/"+items(list)[0]["id"].(string)+"/video", nil)
	assert.Equal(t, http.StatusNotFound, status, "an alert without a video")
	select {
	case event := <-events:
		t.Fatalf("petro hears of another group's video: %s", event)
	case <-time.After(300 * time.Millisecond):
	}
}

func TestOperatorsHearWhenAVideoIsStored(t *testing.T) {
	i := install(t)
	supervisor := i.signIn("supervisor")
	events, _ := i.follow(supervisor, "")
	id, _ := i.storeVideo()
	i.deps.Announce()
	_, first := next(t, events)
	assert.Equal(t, id, first["id"])
	_, second := next(t, events)
	assert.Equal(t, id, second["id"])
	assert.Equal(t, first["version"], second["version"], "the alert itself is as it was")
	assert.Equal(t, "stored", second["video"].(object)["state"])
}
