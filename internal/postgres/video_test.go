//go:build integration

package postgres_test

import (
	"bytes"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"

	"github.com/lecorrr/cctv-platform/internal/alert"
	"github.com/lecorrr/cctv-platform/internal/gen/eventsv1"
	"github.com/lecorrr/cctv-platform/internal/postgres"
	"github.com/lecorrr/cctv-platform/internal/testenv"
)

func (s *site) connect(t *testing.T, camera, source string) {
	t.Helper()
	require.NoError(t, s.owner.ConnectStream(t.Context(), "setup", camera, "rtsp://"+camera, func(uuid.UUID) []byte { return []byte(source) }))
}

// raise makes an alert at the north camera and returns what the recorder hears of it.
func (s *site) raise(t *testing.T, plate string) alert.Raised {
	t.Helper()
	seen := time.Now().Add(-time.Minute).UTC().Truncate(time.Millisecond)
	s.see(t, s.watch(t, plate), s.north, seen)
	return alert.Raised{ID: s.alerts(t, s.olena)[0].ID, CameraID: s.north, SeenAt: seen}
}

func TestTheAddressOfACameraIsForTheRecorderOnly(t *testing.T) {
	s := newSite(t)
	s.connect(t, "north 1", "sealed")
	recorder := s.db.Store("cctv_recorder")
	streams, err := recorder.Streams(t.Context())
	require.NoError(t, err)
	assert.Equal(t, []postgres.Stream{{CameraID: s.north, Source: []byte("sealed")}}, streams)

	denied := func(err error) bool { return err != nil && strings.Contains(err.Error(), "permission denied") }
	for service, store := range map[string]*postgres.Store{"API": s.api, "alerter": s.alerter, "ingest": s.db.Store("cctv_ingest")} {
		_, err := store.Streams(t.Context())
		assert.True(t, denied(err), "the %s reads the addresses: %v", service, err)
	}
	_, err = recorder.SignInRecord(t.Context(), "olena")
	assert.True(t, denied(err), "the recorder reads users: %v", err)
	_, err = recorder.WatchedPlates(t.Context())
	assert.True(t, denied(err), "the recorder reads the watchlist: %v", err)
	err = recorder.ConnectStream(t.Context(), "recorder", "south 1", "x", func(uuid.UUID) []byte { return []byte("x") })
	assert.True(t, denied(err), "the recorder connects cameras: %v", err)
	err = s.api.FinishVideo(t.Context(), alert.Video{AlertID: s.raise(t, "AA1234BB").ID, State: alert.VideoMissing})
	assert.True(t, denied(err), "the API decides about videos: %v", err)
}

func TestConnectingACamera(t *testing.T) {
	s := newSite(t)
	s.connect(t, "north 1", "old password")
	s.connect(t, "north 1", "new password")
	streams, err := s.owner.Streams(t.Context())
	require.NoError(t, err)
	require.Len(t, streams, 1)
	assert.Equal(t, "new password", string(streams[0].Source))

	require.ErrorIs(t, s.owner.ConnectStream(t.Context(), "setup", "nowhere", "x", func(uuid.UUID) []byte { return nil }), postgres.ErrNotFound)
	require.ErrorIs(t, s.owner.DisconnectStream(t.Context(), "setup", "south 1"), postgres.ErrNotFound)
	require.NoError(t, s.owner.DisconnectStream(t.Context(), "setup", "north 1"))
	var recorded string
	s.db.Value(&recorded, `SELECT string_agg(action || ' ' || coalesce(object, ''), ', ' ORDER BY seq) FROM audit_records WHERE action LIKE 'camera.%'`)
	assert.Equal(t, "camera.connect north 1, camera.connect north 1, camera.disconnect north 1", recorded)
}

func TestTheStateOfACamera(t *testing.T) {
	s := newSite(t)
	s.connect(t, "north 1", "sealed")
	recorder := s.db.Store("cctv_recorder")
	save := func(online bool, since time.Time, problem string) postgres.CameraVideo {
		t.Helper()
		require.NoError(t, recorder.SaveStreamStates(t.Context(), []postgres.StreamState{{CameraID: s.north, Online: online, Since: since, Problem: problem}}))
		cameras, err := s.owner.AllCameras(t.Context())
		require.NoError(t, err)
		require.Len(t, cameras, 2)
		assert.Nil(t, cameras[1].Online, "south 1 has no video")
		return cameras[0]
	}
	went := save(false, time.Time{}, "connection refused")
	assert.False(t, *went.Online)
	assert.Equal(t, "connection refused", *went.Problem)
	still := save(false, time.Time{}, "401")
	assert.Equal(t, *went.Since, *still.Since, "another problem does not make it a new outage")

	back := time.Now().Add(-3 * time.Second).Truncate(time.Millisecond)
	online := save(true, back, "")
	assert.True(t, *online.Online)
	assert.WithinDuration(t, back, *online.Since, 0)
	again := save(true, back, "")
	assert.Equal(t, *online.CheckedAt, *again.CheckedAt, "nothing is written while nothing changes")
	require.NoError(t, s.db.Exec(`UPDATE camera_streams SET checked_at = now() - interval '61 seconds'`))
	assert.WithinDuration(t, time.Now(), *save(true, back, "").CheckedAt, 10*time.Second)

	reconnected := save(true, back.Add(time.Second), "")
	assert.WithinDuration(t, back.Add(time.Second), *reconnected.Since, 0, "it was away for a moment")
	assert.WithinDuration(t, time.Now(), *save(false, time.Time{}, "EOF").Since, 10*time.Second)
}

func TestAVideoIsTakenByOneAtATime(t *testing.T) {
	s := newSite(t)
	s.connect(t, "north 1", "sealed")
	require.NoError(t, s.db.Exec(`UPDATE camera_streams SET connected_at = now() - interval '1 day'`))
	recorder := s.db.Store("cctv_recorder")
	raised := s.raise(t, "AA1234BB")
	for range 2 {
		require.NoError(t, recorder.PlanVideos(t.Context(), []alert.Raised{raised, raised}), "the stream delivers an alert more than once")
	}

	var taken []alert.Video
	var mu sync.Mutex
	var group sync.WaitGroup
	for range 8 {
		group.Go(func() {
			if videos, err := recorder.TakeDueVideos(t.Context(), 10); assert.NoError(t, err) {
				mu.Lock()
				defer mu.Unlock()
				taken = append(taken, videos...)
			}
		})
	}
	group.Wait()
	require.Len(t, taken, 1)
	assert.Equal(t, raised.ID, taken[0].AlertID)

	require.NoError(t, s.db.Exec(`UPDATE alert_videos SET next_try_at = now()`))
	videos, err := recorder.TakeDueVideos(t.Context(), 10)
	require.NoError(t, err)
	assert.Len(t, videos, 1, "it is offered again when the first one has not finished")
	var wait time.Duration
	s.db.Value(&wait, `SELECT next_try_at - now() FROM alert_videos`)
	assert.Greater(t, wait, 25*time.Second)
}

func TestTheVideoOfAnAlertIsAnnounced(t *testing.T) {
	s := newSite(t)
	s.connect(t, "north 1", "sealed")
	require.NoError(t, s.db.Exec(`UPDATE camera_streams SET connected_at = now() - interval '1 day'`))
	recorder := s.db.Store("cctv_recorder")
	raised := s.raise(t, "AA1234BB")
	require.NoError(t, recorder.PlanVideos(t.Context(), []alert.Raised{raised}))
	hash := bytes.Repeat([]byte{7}, 32)
	stored := alert.Video{
		AlertID: raised.ID, CameraID: s.north, State: alert.VideoStored, From: raised.SeenAt.Add(-10 * time.Second), To: raised.SeenAt.Add(12 * time.Second),
		File: "2026-12-01/x.mp4", Size: 1234, SHA256: hash,
	}
	require.NoError(t, recorder.FinishVideo(t.Context(), stored))

	var subject, id string
	var announced eventsv1.AlertVideo
	_, err := s.api.PublishOutbox(t.Context(), func(messages []postgres.OutboxMessage) error {
		last := messages[len(messages)-1]
		subject, id = last.Subject, last.MessageID
		return proto.Unmarshal(last.Payload, &announced)
	})
	require.NoError(t, err)
	assert.Equal(t, "alerts.v1."+s.north.String()+".video", subject)
	assert.Equal(t, raised.ID.String()+":video", id)
	assert.Equal(t, eventsv1.VideoState_VIDEO_STATE_STORED, announced.GetState())
	assert.Equal(t, hash, announced.GetSha256())
	assert.Equal(t, stored.To, announced.GetEndsAt().AsTime())
	counts, err := s.owner.CountVideos(t.Context())
	require.NoError(t, err)
	assert.Equal(t, map[alert.VideoState]int{alert.VideoStored: 1}, counts)
}

func TestTheDatabaseRefusesABadVideo(t *testing.T) {
	s := newSite(t)
	s.connect(t, "north 1", "sealed")
	require.NoError(t, s.db.Exec(`UPDATE camera_streams SET connected_at = now() - interval '1 day'`))
	require.NoError(t, s.db.Store("cctv_recorder").PlanVideos(t.Context(), []alert.Raised{s.raise(t, "AA1234BB")}))
	const file = `file = 'x', size_bytes = 1, sha256 = sha256('x')`
	refused(t, s.db, map[string]string{
		"alert_videos_known_state":             `UPDATE alert_videos SET state = 'lost', next_try_at = NULL`,
		"alert_videos_sha256":                  `UPDATE alert_videos SET state = 'stored', next_try_at = NULL, file = 'x', size_bytes = 1, sha256 = 'x'`,
		"alert_videos_end_after_start":         `UPDATE alert_videos SET ends_at = starts_at`,
		"alert_videos_pending_are_tried_again": `UPDATE alert_videos SET next_try_at = NULL`,
		"alert_videos_stored_have_a_file":      `UPDATE alert_videos SET ` + file,
	})
}

func TestAnUpdateBringsANewRole(t *testing.T) {
	db := testenv.StartPostgres(t)
	role := "cctv_test_" + strings.ToLower(uuid.NewString()[:8])
	t.Cleanup(func() { assert.NoError(t, db.Exec(`DROP ROLE IF EXISTS `+role)) })
	signIn := func(password string) error {
		conn, err := pgx.Connect(t.Context(), strings.Replace(db.RoleURL(role), ":test@", ":"+password+"@", 1))
		if err == nil {
			conn.Close(t.Context())
		}
		return err
	}
	require.Error(t, signIn("first"))
	require.NoError(t, postgres.SetUpRoles(t.Context(), db.OwnerURL(), map[string]string{role: "first"}))
	require.NoError(t, signIn("first"))
	const awkward = `it's\"$$;--`
	require.NoError(t, postgres.SetUpRoles(t.Context(), db.OwnerURL(), map[string]string{role: awkward}))
	config, err := pgx.ParseConfig(db.RoleURL(role))
	require.NoError(t, err)
	config.Password = awkward
	conn, err := pgx.ConnectConfig(t.Context(), config)
	require.NoError(t, err)
	conn.Close(t.Context())
	require.Error(t, signIn("first"), "the old password is dead")
	var rights int
	db.Value(&rights, `SELECT count(*) FROM pg_roles WHERE rolname = $1 AND (rolsuper OR rolcreaterole OR rolcreatedb OR rolbypassrls)`, role)
	assert.Zero(t, rights)
}
