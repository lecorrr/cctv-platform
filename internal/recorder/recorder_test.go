//go:build integration

package recorder

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lecorrr/cctv-platform/internal/access"
	"github.com/lecorrr/cctv-platform/internal/alert"
	"github.com/lecorrr/cctv-platform/internal/audit"
	"github.com/lecorrr/cctv-platform/internal/mediamtx"
	"github.com/lecorrr/cctv-platform/internal/postgres"
	"github.com/lecorrr/cctv-platform/internal/sealed"
	"github.com/lecorrr/cctv-platform/internal/testenv"
	"github.com/lecorrr/cctv-platform/internal/video"
	"github.com/lecorrr/cctv-platform/internal/videofiles"
)

// server plays MediaMTX, so that a test can restart it and let it say anything.
type server struct {
	*httptest.Server
	mu      sync.Mutex
	sources map[string]string
	told    []string
	refuse  string // a source that it does not take
	away    bool
	dead    map[string]string // the problem by source

	recorded []video.Span
	cut      func(w http.ResponseWriter)
}

func newServer(t *testing.T) *server {
	t.Helper()
	s := &server{sources: map[string]string{}, dead: map[string]string{}}
	s.Server = httptest.NewServer(s)
	t.Cleanup(s.Close)
	return s
}

func (s *server) restart() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sources = map[string]string{}
}

// news returns what the server was told since the last call.
func (s *server) news() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	news := s.told
	s.told = nil
	return news
}

func (s *server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.away {
		http.Error(w, "{}", http.StatusBadGateway)
		return
	}
	name := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
	items := []map[string]any{}
	switch action := strings.TrimSuffix(r.URL.Path, "/"+name); {
	case r.URL.Path == "/v3/config/paths/list", r.URL.Path == "/v3/paths/list":
		for name, source := range s.sources {
			items = append(items, map[string]any{"name": name, "online": true, "recording": s.dead[source] == "", "availableTime": "2026-12-22T20:00:00Z"})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"pageCount": 1, "items": items})
	case action == "/v3/paths/static-sources/get":
		_ = json.NewEncoder(w).Encode(map[string]any{"lastError": s.dead[s.sources[name]]})
	case action == "/v3/config/paths/add", action == "/v3/config/paths/replace":
		var body struct{ Source string }
		_ = json.NewDecoder(r.Body).Decode(&body)
		_, known := s.sources[name]
		if body.Source == s.refuse || known == strings.HasSuffix(action, "add") {
			http.Error(w, `{"error":"refused"}`, http.StatusBadRequest)
			return
		}
		s.sources[name] = body.Source
		s.told = append(s.told, action[strings.LastIndex(action, "/")+1:]+" "+body.Source)
	case action == "/v3/config/paths/delete":
		s.told = append(s.told, "delete "+s.sources[name])
		delete(s.sources, name)
	case r.URL.Path == "/list":
		parts := []map[string]any{}
		for _, r := range s.recorded {
			parts = append(parts, map[string]any{"start": r.From, "duration": r.Duration().Seconds()})
		}
		if len(parts) == 0 {
			http.Error(w, `{"error":"no recording segments found"}`, http.StatusNotFound)
			return
		}
		_ = json.NewEncoder(w).Encode(parts)
	case r.URL.Path == "/get":
		s.cut(w)
	default:
		http.Error(w, r.URL.Path, http.StatusTeapot)
	}
}

type site struct {
	t      *testing.T
	db     *testenv.Postgres
	owner  *postgres.Store
	store  *postgres.Store
	key    *sealed.Key
	server *server
	ids    map[string]uuid.UUID
}

func newSite(t *testing.T, cameras ...string) *site {
	t.Helper()
	s := &site{t: t, db: testenv.StartPostgres(t), server: newServer(t), ids: map[string]uuid.UUID{}}
	var err error
	s.owner, err = postgres.Open(t.Context(), s.db.OwnerURL(), "test")
	require.NoError(t, err)
	t.Cleanup(s.owner.Close)
	s.store = s.db.Store("cctv_recorder")
	s.key, err = sealed.NewKey(strings.Repeat("secret", 8), sealed.Cameras)
	require.NoError(t, err)
	var registered []postgres.NewCamera
	for _, name := range cameras {
		registered = append(registered, postgres.NewCamera{Name: name, Group: "all"})
	}
	ids, err := s.owner.AddDevice(t.Context(), "setup", "server", "key", registered, 10)
	require.NoError(t, err)
	for i, name := range cameras {
		s.ids[name] = ids[i]
	}
	return s
}

func (s *site) connect(camera, source string) {
	s.t.Helper()
	require.NoError(s.t, s.owner.ConnectStream(s.t.Context(), "setup", camera, "address", func(id uuid.UUID) []byte { return s.key.Seal(source, id.String()) }))
	require.NoError(s.t, s.db.Exec(`UPDATE camera_streams SET connected_at = now() - interval '1 day'`))
}

func (s *site) cameras() *Cameras {
	return NewCameras(s.store, mediamtx.NewControl(s.server.URL, mediamtx.Access{}), s.key, testenv.Logger(s.t))
}

func (s *site) states() map[string]string {
	s.t.Helper()
	all, err := s.owner.AllCameras(s.t.Context())
	require.NoError(s.t, err)
	states := map[string]string{}
	for _, c := range all {
		switch {
		case c.Online == nil:
			states[c.Name] = "no video"
		case c.CheckedAt == nil:
			states[c.Name] = "not checked"
		case *c.Online:
			states[c.Name] = "recorded"
		default:
			states[c.Name] = *c.Problem
		}
	}
	return states
}

func TestTheServerIsKeptInLine(t *testing.T) {
	s := newSite(t, "gate", "yard", "roof")
	s.connect("gate", "rtsp://a:1@gate/main")
	s.connect("yard", "rtsp://yard/main")
	s.server.dead["rtsp://yard/main"] = "connection refused"
	s.server.sources["by hand"] = "rtsp://somebody/else"
	cameras := s.cameras()

	require.NoError(t, cameras.look(t.Context()))
	assert.ElementsMatch(t, []string{"add rtsp://a:1@gate/main", "add rtsp://yard/main"}, s.server.news())
	assert.Equal(t, map[string]string{"gate": "recorded", "yard": "connection refused", "roof": "no video"}, s.states())

	require.NoError(t, cameras.look(t.Context()))
	assert.Empty(t, s.server.news(), "nothing has changed")

	delete(s.server.dead, "rtsp://yard/main")
	s.connect("gate", "rtsp://a:2@gate/main")
	require.NoError(t, cameras.look(t.Context()))
	assert.Equal(t, []string{"replace rtsp://a:2@gate/main"}, s.server.news())
	assert.Equal(t, "recorded", s.states()["yard"])

	require.NoError(t, s.owner.DisconnectStream(t.Context(), "setup", "yard"))
	require.NoError(t, cameras.look(t.Context()))
	assert.Equal(t, []string{"delete rtsp://yard/main"}, s.server.news())
	assert.Contains(t, s.server.sources, "by hand")
}

func TestRestarts(t *testing.T) {
	s := newSite(t, "gate")
	s.connect("gate", "rtsp://gate/main")
	cameras := s.cameras()
	require.NoError(t, cameras.look(t.Context()))
	s.server.news()

	s.server.restart()
	require.NoError(t, cameras.look(t.Context()))
	assert.Equal(t, []string{"add rtsp://gate/main"}, s.server.news(), "after a restart of the server, which has forgotten everything")

	require.NoError(t, s.cameras().look(t.Context()))
	assert.Equal(t, []string{"replace rtsp://gate/main"}, s.server.news(), "after a restart of the recorder, which does not know what it told")

	s.server.away = true
	require.ErrorIs(t, cameras.look(t.Context()), mediamtx.ErrUnavailable)
	assert.Equal(t, mediamtx.ErrUnavailable.Error(), s.states()["gate"], "nothing is recorded without the server")
	s.server.away = false
	s.server.restart()
	require.NoError(t, cameras.look(t.Context()))
	assert.Equal(t, "recorded", s.states()["gate"])
	s.server.news()

	s.server.restart()
	s.store.Close() // PostgreSQL is away
	require.Error(t, cameras.look(t.Context()))
	assert.Equal(t, []string{"add rtsp://gate/main"}, s.server.news(), "the recorder goes on with what it knows")
}

func TestOneBadCameraDoesNotStopTheOthers(t *testing.T) {
	s := newSite(t, "a", "bad address", "other key", "z")
	s.server.refuse = "nonsense"
	s.connect("a", "rtsp://a")
	s.connect("bad address", "nonsense")
	s.connect("z", "rtsp://z")
	foreign, err := sealed.NewKey(strings.Repeat("another secret", 4), sealed.Cameras)
	require.NoError(t, err)
	require.NoError(t, s.owner.ConnectStream(t.Context(), "setup", "other key", "address", func(id uuid.UUID) []byte { return foreign.Seal("rtsp://x", id.String()) }))

	require.NoError(t, s.cameras().look(t.Context()))
	states := s.states()
	assert.Equal(t, "recorded", states["a"])
	assert.Equal(t, "recorded", states["z"])
	assert.Contains(t, states["bad address"], "refused")
	assert.Equal(t, "not checked", states["other key"])
}

// clip is the smallest file that passes for a video of some seconds.
func clip(seconds uint32) []byte {
	box := func(kind string, body []byte) []byte {
		return append(append(binary.BigEndian.AppendUint32(nil, uint32(8+len(body))), kind...), body...)
	}
	header := make([]byte, 100)
	binary.BigEndian.PutUint32(header[12:], 1)
	binary.BigEndian.PutUint32(header[16:], seconds)
	return append(box("moov", box("mvhd", header)), box("mdat", []byte("pictures"))...)
}

type videoSite struct {
	*site
	videos *Videos
	olena  postgres.User
}

func newVideoSite(t *testing.T) *videoSite {
	t.Helper()
	s := newSite(t, "gate", "no video")
	s.connect("gate", "rtsp://gate")
	files, err := videofiles.Open(t.TempDir())
	require.NoError(t, err)
	require.NoError(t, s.owner.AddUser(t.Context(), "setup", postgres.NewUser{Login: "olena", PasswordHash: "x", Role: access.Supervisor, CameraGroups: []string{"all"}}))
	record, err := s.owner.SignInRecord(t.Context(), "olena")
	require.NoError(t, err)
	return &videoSite{site: s, olena: record.User, videos: &Videos{
		Store: s.store, Recordings: mediamtx.NewRecordings(s.server.URL, mediamtx.Access{}), Files: files, MaxAge: 24 * time.Hour, Log: testenv.Logger(t),
	}}
}

// raise makes an alert and passes it to the recorder, as the stream does.
func (s *videoSite) raise(camera, plate string, ago time.Duration) (uuid.UUID, time.Time) {
	s.t.Helper()
	entry, err := s.owner.AddWatchEntry(s.t.Context(), s.olena, "", postgres.NewWatchEntry{Plate: plate, Reason: "stolen, case 17", Priority: alert.High})
	require.NoError(s.t, err)
	seen := time.Now().Add(-ago).UTC().Truncate(time.Millisecond)
	_, err = s.db.Store("cctv_alerter").RecordSighting(s.t.Context(), alert.Sighting{DetectionID: uuid.New(), WatchEntryID: entry.ID, CameraID: s.ids[camera], PlateRead: plate, SeenAt: seen})
	require.NoError(s.t, err)
	alerts, err := s.owner.Alerts(s.t.Context(), s.olena.ID, postgres.AlertFilter{Limit: 1})
	require.NoError(s.t, err)
	raised := alert.Raised{ID: alerts[0].ID, CameraID: s.ids[camera], SeenAt: seen}
	require.NoError(s.t, s.videos.Plan(s.t.Context(), []alert.Raised{raised, raised}))
	return raised.ID, seen
}

func (s *videoSite) keepDue() error {
	s.t.Helper()
	due, err := s.store.TakeDueVideos(s.t.Context(), 10)
	require.NoError(s.t, err)
	require.Len(s.t, due, 1)
	return s.videos.keep(s.t.Context(), due[0])
}

func (s *videoSite) alert(id uuid.UUID) alert.Alert {
	s.t.Helper()
	a, err := s.db.Store("cctv_api").Alert(s.t.Context(), s.olena.ID, id)
	require.NoError(s.t, err)
	return a
}

func (s *videoSite) count(what string) (n int) {
	s.t.Helper()
	s.db.Value(&n, what)
	return n
}

const (
	announced = `SELECT count(*) FROM outbox WHERE subject LIKE '%.video'`
	audited   = `SELECT count(*) FROM audit_records WHERE action = 'alert.video_store'`
)

func TestTheVideoOfAnAlertIsKept(t *testing.T) {
	s := newVideoSite(t)
	id, seen := s.raise("gate", "AA1234BB", time.Minute)
	assert.Equal(t, alert.VideoPending, *s.alert(id).VideoState)
	s.server.recorded = []video.Span{video.Around(seen)}
	s.server.cut = func(w http.ResponseWriter) { _, _ = w.Write(clip(30)) }
	require.NoError(t, s.keepDue())

	a := s.alert(id)
	hash := sha256.Sum256(clip(30))
	assert.Equal(t, alert.VideoStored, *a.VideoState)
	assert.Equal(t, hash[:], a.VideoSHA256)
	assert.WithinDuration(t, seen.Add(-10*time.Second), *a.VideoFrom, 0)
	assert.WithinDuration(t, seen.Add(20*time.Second), *a.VideoTo, 0)
	onDisk, err := s.videos.Files.Hash(*a.VideoFile)
	require.NoError(t, err)
	assert.Equal(t, hash[:], onDisk)
	assert.Equal(t, 1, s.count(announced))
	var record string
	s.db.Value(&record, `SELECT details->>'sha256' FROM audit_records WHERE action = 'alert.video_store' AND object = $1`, id.String())
	assert.Equal(t, fmt.Sprintf("%x", hash), record, "the audit log holds the hash")
	_, err = audit.Verify(func(check func(audit.Record) error) error { return s.owner.EachAuditRecord(t.Context(), check) }, audit.Head{})
	require.NoError(t, err)

	// A second one who has cut the same video changes nothing.
	require.NoError(t, s.store.FinishVideo(t.Context(), alert.Video{AlertID: id, CameraID: s.ids["gate"], State: alert.VideoMissing, From: seen, To: seen.Add(time.Second)}))
	assert.Equal(t, alert.VideoStored, *s.alert(id).VideoState)
	assert.Equal(t, 1, s.count(announced))
	assert.Equal(t, 1, s.count(audited))
}

func TestWhatIsNotRecorded(t *testing.T) {
	for name, tc := range map[string]struct {
		ago      time.Duration
		recorded func(wanted video.Span) []video.Span
		cut      func(w http.ResponseWriter)
		away     bool
		state    alert.VideoState
		length   time.Duration
		problem  error
	}{
		"the end is still being written": {
			ago:      21 * time.Second,
			recorded: func(w video.Span) []video.Span { return []video.Span{{From: w.From, To: w.To.Add(-2 * time.Second)}} },
			state:    alert.VideoPending, length: 30 * time.Second,
		},
		"the camera went away": {
			ago:      2 * time.Minute,
			recorded: func(w video.Span) []video.Span { return []video.Span{{From: w.From, To: w.From.Add(12 * time.Second)}} },
			cut:      func(w http.ResponseWriter) { _, _ = w.Write(clip(12)) },
			state:    alert.VideoStored, length: 12 * time.Second,
		},
		"the camera was away all the time": {ago: 2 * time.Minute, state: alert.VideoMissing, length: 30 * time.Second},
		"the server is away":               {ago: 2 * time.Minute, away: true, state: alert.VideoPending, length: 30 * time.Second, problem: mediamtx.ErrUnavailable},
		"the server was away for too long": {ago: 25 * time.Hour, away: true, state: alert.VideoMissing, length: 30 * time.Second},
		"the transfer ends early": {
			ago:      2 * time.Minute,
			recorded: func(w video.Span) []video.Span { return []video.Span{w} },
			cut:      func(w http.ResponseWriter) { _, _ = w.Write(clip(30)[:120]) },
			state:    alert.VideoPending, length: 30 * time.Second, problem: video.ErrDamaged,
		},
	} {
		t.Run(name, func(t *testing.T) {
			s := newVideoSite(t)
			require.NoError(t, s.db.Exec(`UPDATE camera_streams SET connected_at = now() - interval '7 days'`))
			id, seen := s.raise("gate", "AA1234BB", tc.ago)
			require.NoError(t, s.db.Exec(`UPDATE alert_videos SET next_try_at = now()`))
			if tc.recorded != nil {
				s.server.recorded = tc.recorded(video.Around(seen))
			}
			s.server.cut, s.server.away = tc.cut, tc.away
			err := s.keepDue()
			if tc.problem != nil {
				require.ErrorIs(t, err, tc.problem)
			} else {
				require.NoError(t, err)
			}
			a := s.alert(id)
			assert.Equal(t, tc.state, *a.VideoState)
			assert.Equal(t, tc.length, a.VideoTo.Sub(*a.VideoFrom))
			finished := 0
			if tc.state != alert.VideoPending {
				finished = 1
				_, err := s.store.TakeDueVideos(t.Context(), 10)
				require.NoError(t, err)
			}
			assert.Equal(t, finished, s.count(announced), "operators hear when it is decided, also when there is none")
			assert.Equal(t, tc.state == alert.VideoStored, s.count(audited) == 1)
			due, err := s.store.TakeDueVideos(t.Context(), 10)
			require.NoError(t, err)
			assert.Empty(t, due, "it is not offered again at once")
		})
	}
}

func TestAlertsWithoutVideo(t *testing.T) {
	s := newVideoSite(t)
	id, _ := s.raise("no video", "AA0001AA", time.Minute)
	assert.Nil(t, s.alert(id).VideoState, "the camera has none")

	require.NoError(t, s.db.Exec(`UPDATE camera_streams SET connected_at = now()`))
	id, _ = s.raise("gate", "AA0002AA", 15*time.Second)
	assert.Nil(t, s.alert(id).VideoState, "the camera had none then, and what came afterwards does not show the vehicle")

	err := s.videos.Plan(t.Context(), []alert.Raised{{ID: uuid.New(), CameraID: s.ids["gate"], SeenAt: time.Now()}})
	require.ErrorIs(t, err, postgres.ErrRefused, "there is no such alert")
	require.NotErrorIs(t, s.videos.Plan(t.Context(), nil), postgres.ErrRefused)
}
