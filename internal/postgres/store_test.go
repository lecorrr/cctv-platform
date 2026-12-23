//go:build integration

package postgres_test

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"

	"github.com/lecorrr/cctv-platform/internal/access"
	"github.com/lecorrr/cctv-platform/internal/alert"
	"github.com/lecorrr/cctv-platform/internal/audit"
	"github.com/lecorrr/cctv-platform/internal/gen/eventsv1"
	"github.com/lecorrr/cctv-platform/internal/postgres"
	"github.com/lecorrr/cctv-platform/internal/testenv"
)

// site is a small installation: two groups with one camera each, olena sees north and petro sees south.
type site struct {
	db           *testenv.Postgres
	owner        *postgres.Store
	api          *postgres.Store
	alerter      *postgres.Store
	north, south uuid.UUID
	olena, petro postgres.User
}

func newSite(t *testing.T) *site {
	t.Helper()
	db := testenv.StartPostgres(t)
	owner, err := postgres.Open(t.Context(), db.OwnerURL(), "test")
	require.NoError(t, err)
	t.Cleanup(owner.Close)
	s := &site{db: db, owner: owner, api: db.Store("cctv_api"), alerter: db.Store("cctv_alerter")}
	cameras, err := owner.AddDevice(t.Context(), "setup", "gate server", "key", []postgres.NewCamera{
		{Name: "north 1", Group: "north"}, {Name: "south 1", Group: "south"},
	}, 10)
	require.NoError(t, err)
	s.north, s.south = cameras[0], cameras[1]
	s.olena = s.addUser(t, "olena", access.Supervisor, "north")
	s.petro = s.addUser(t, "petro", access.Supervisor, "south")
	return s
}

func (s *site) addUser(t *testing.T, login string, role access.Role, groups ...string) postgres.User {
	t.Helper()
	require.NoError(t, s.owner.AddUser(t.Context(), "setup", postgres.NewUser{Login: login, PasswordHash: "x", Role: role, CameraGroups: groups}))
	record, err := s.api.SignInRecord(t.Context(), login)
	require.NoError(t, err)
	return record.User
}

func (s *site) watch(t *testing.T, plate string) uuid.UUID {
	t.Helper()
	entry, err := s.api.AddWatchEntry(t.Context(), s.olena, "", postgres.NewWatchEntry{Plate: plate, Reason: "stolen, case 17-2026", Priority: alert.High})
	require.NoError(t, err)
	return entry.ID
}

func (s *site) see(t *testing.T, entry, camera uuid.UUID, at time.Time) alert.Sighting {
	t.Helper()
	sg := alert.Sighting{DetectionID: uuid.New(), WatchEntryID: entry, CameraID: camera, PlateRead: "AA1234BB", SeenAt: at}
	changed, err := s.alerter.RecordSighting(t.Context(), sg)
	require.NoError(t, err)
	require.True(t, changed)
	return sg
}

func (s *site) alerts(t *testing.T, user postgres.User) []alert.Alert {
	t.Helper()
	alerts, err := s.api.Alerts(t.Context(), user.ID, postgres.AlertFilter{Limit: 100})
	require.NoError(t, err)
	return alerts
}

var noon = time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

func TestSightingsOfOneVisitShareAnAlert(t *testing.T) {
	s := newSite(t)
	entry := s.watch(t, "AA1234BB")
	s.see(t, entry, s.north, noon)
	s.see(t, entry, s.north, noon.Add(4*time.Minute))
	s.see(t, entry, s.north, noon.Add(-time.Minute)) // arrived late
	s.see(t, entry, s.north, noon.Add(20*time.Minute))

	alerts := s.alerts(t, s.olena)
	require.Len(t, alerts, 2, "the car came back after a while")
	second, first := alerts[0], alerts[1]
	assert.Equal(t, 1, second.Sightings)
	assert.Equal(t, 3, first.Sightings)
	assert.Equal(t, 3, first.Version)
	assert.Equal(t, noon.Add(-time.Minute), first.FirstSeenAt.UTC())
	assert.Equal(t, noon.Add(4*time.Minute), first.LastSeenAt.UTC())
	assert.Equal(t, "north 1", first.CameraName)
	assert.Equal(t, "stolen, case 17-2026", first.Reason)
}

func TestARepeatedDetectionIsCountedOnce(t *testing.T) {
	s := newSite(t)
	sg := s.see(t, s.watch(t, "AA1234BB"), s.north, noon)
	changed, err := s.alerter.RecordSighting(t.Context(), sg)
	require.NoError(t, err)
	assert.False(t, changed)
	assert.Equal(t, 1, s.alerts(t, s.olena)[0].Sightings)
}

func TestAnExactReadReplacesALookalike(t *testing.T) {
	s := newSite(t)
	entry := s.watch(t, "AA1234BB")
	for _, sg := range []alert.Sighting{
		{PlateRead: "AA12348B", Lookalike: true}, {PlateRead: "AA1234BB"}, {PlateRead: "AA1234B8", Lookalike: true},
	} {
		sg.DetectionID, sg.WatchEntryID, sg.CameraID, sg.SeenAt = uuid.New(), entry, s.north, noon
		_, err := s.alerter.RecordSighting(t.Context(), sg)
		require.NoError(t, err)
	}
	alerts := s.alerts(t, s.olena)
	require.Len(t, alerts, 1)
	assert.False(t, alerts[0].Lookalike)
	assert.Equal(t, "AA1234BB", alerts[0].PlateRead)
}

func TestTwoAlertersRaiseOneAlert(t *testing.T) {
	s := newSite(t)
	entry := s.watch(t, "AA1234BB")
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() {
			_, err := s.alerter.RecordSighting(t.Context(), alert.Sighting{
				DetectionID: uuid.New(), WatchEntryID: entry, CameraID: s.north, PlateRead: "AA1234BB", SeenAt: noon,
			})
			assert.NoError(t, err)
		})
	}
	wg.Wait()
	alerts := s.alerts(t, s.olena)
	require.Len(t, alerts, 1)
	assert.Equal(t, 20, alerts[0].Sightings)
}

func TestARemovedEntryRaisesNothing(t *testing.T) {
	s := newSite(t)
	entry := s.watch(t, "AA1234BB")
	require.NoError(t, s.api.RemoveWatchEntry(t.Context(), s.olena, "", entry))
	changed, err := s.alerter.RecordSighting(t.Context(), alert.Sighting{
		DetectionID: uuid.New(), WatchEntryID: entry, CameraID: s.north, PlateRead: "AA1234BB", SeenAt: noon,
	})
	require.NoError(t, err)
	assert.False(t, changed)
}

func TestASightingFromAnUnknownCameraIsRefused(t *testing.T) {
	s := newSite(t)
	changed, err := s.alerter.RecordSighting(t.Context(), alert.Sighting{
		DetectionID: uuid.New(), WatchEntryID: s.watch(t, "AA1234BB"), CameraID: uuid.New(), PlateRead: "AA1234BB", SeenAt: noon,
	})
	require.ErrorIs(t, err, postgres.ErrRefused)
	assert.False(t, changed)
}

func TestOnlyOneOperatorGetsAnAlert(t *testing.T) {
	s := newSite(t)
	s.see(t, s.watch(t, "AA1234BB"), s.north, noon)
	id := s.alerts(t, s.olena)[0].ID
	taras := s.addUser(t, "taras", access.Operator, "north")

	errs := make(chan error, 2)
	for _, user := range []postgres.User{s.olena, taras} {
		go func() {
			_, err := s.api.AcknowledgeAlert(t.Context(), user, "", id)
			errs <- err
		}()
	}
	results := []error{<-errs, <-errs}
	assert.Len(t, slices.DeleteFunc(slices.Clone(results), func(err error) bool { return err != nil }), 1, "%v", results)
	assert.True(t, errors.Is(results[0], postgres.ErrConflict) || errors.Is(results[1], postgres.ErrConflict))
}

func TestClosingAnAlert(t *testing.T) {
	s := newSite(t)
	entry := s.watch(t, "AA1234BB")
	s.see(t, entry, s.north, noon)
	id := s.alerts(t, s.olena)[0].ID

	closed, err := s.api.CloseAlert(t.Context(), s.olena, "10.0.0.7", id, "confirmed", "patrol sent")
	require.NoError(t, err)
	assert.Equal(t, alert.Closed, closed.Status)
	assert.Equal(t, "olena", *closed.ClosedBy)
	_, err = s.api.AcknowledgeAlert(t.Context(), s.olena, "", id)
	require.ErrorIs(t, err, postgres.ErrConflict)

	s.see(t, entry, s.north, noon.Add(time.Minute))
	assert.Len(t, s.alerts(t, s.olena), 2, "a sighting after the closing is a new alert")
}

func TestUsersSeeOnlyTheirCameras(t *testing.T) {
	s := newSite(t)
	s.see(t, s.watch(t, "AA1234BB"), s.north, noon)
	id := s.alerts(t, s.olena)[0].ID

	assert.Empty(t, s.alerts(t, s.petro))
	_, err := s.api.Alert(t.Context(), s.petro.ID, id)
	require.ErrorIs(t, err, postgres.ErrNotFound)
	_, err = s.api.AcknowledgeAlert(t.Context(), s.petro, "", id)
	require.ErrorIs(t, err, postgres.ErrNotFound)
	_, err = s.api.CloseAlert(t.Context(), s.petro, "", id, "no_action", "")
	require.ErrorIs(t, err, postgres.ErrNotFound)

	cameras, err := s.api.VisibleCameras(t.Context(), s.petro.ID)
	require.NoError(t, err)
	assert.Equal(t, []postgres.Camera{{ID: s.south, Name: "south 1", Group: "south"}}, cameras)
}

func TestDeviceKeysAreRevokedAndReplaced(t *testing.T) {
	s := newSite(t)
	keys := func() [][32]byte {
		devices, err := s.owner.ActiveDevices(t.Context())
		require.NoError(t, err)
		hashes := make([][32]byte, len(devices))
		for i, d := range devices {
			hashes[i] = d.KeyHash
		}
		return hashes
	}
	require.Equal(t, [][32]byte{sha256.Sum256([]byte("key"))}, keys())

	require.NoError(t, s.owner.RevokeDevice(t.Context(), "admin", "gate server"))
	assert.Empty(t, keys())
	require.ErrorIs(t, s.owner.RevokeDevice(t.Context(), "admin", "gate server"), postgres.ErrNotFound)
	require.ErrorIs(t, s.owner.ReplaceDeviceKey(t.Context(), "admin", "gate server", "x"), postgres.ErrNotFound, "a new key does not bring it back")

	require.NoError(t, s.owner.RestoreDevice(t.Context(), "admin", "gate server", "new key", 10))
	assert.Equal(t, [][32]byte{sha256.Sum256([]byte("new key"))}, keys())
	require.ErrorIs(t, s.owner.RestoreDevice(t.Context(), "admin", "gate server", "x", 10), postgres.ErrNotFound, "it is active")
	require.NoError(t, s.owner.ReplaceDeviceKey(t.Context(), "admin", "gate server", "newer key"))
	assert.Equal(t, [][32]byte{sha256.Sum256([]byte("newer key"))}, keys())
	require.ErrorIs(t, s.owner.ReplaceDeviceKey(t.Context(), "admin", "another server", "x"), postgres.ErrNotFound)

	records, err := s.owner.AuditRecords(t.Context(), postgres.AuditFilter{Limit: 3})
	require.NoError(t, err)
	var actions []audit.Action
	for _, r := range records {
		actions = append(actions, r.Action)
	}
	assert.Equal(t, []audit.Action{audit.DeviceKeyReplaced, audit.DeviceRestored, audit.DeviceRevoked}, actions)
}

func TestAPlateIsWatchedOnce(t *testing.T) {
	s := newSite(t)
	first := s.watch(t, "AA1234BB")
	again := postgres.NewWatchEntry{Plate: "AA1234BB", Reason: "stolen, case 17-2026", Priority: alert.Normal}
	_, err := s.api.AddWatchEntry(t.Context(), s.petro, "", again)
	require.ErrorIs(t, err, postgres.ErrConflict)

	require.NoError(t, s.db.Exec(`UPDATE watch_entries SET created_at = now() - interval '2 h', expires_at = now() - interval '1 h'`))
	plates, err := s.alerter.WatchedPlates(t.Context())
	require.NoError(t, err)
	assert.Empty(t, plates, "the entry has expired")

	entry, err := s.api.AddWatchEntry(t.Context(), s.petro, "", again)
	require.NoError(t, err, "an expired entry does not block a new one")
	active := false
	old, err := s.api.WatchEntries(t.Context(), postgres.WatchEntryFilter{Active: &active, Limit: 10})
	require.NoError(t, err)
	require.Len(t, old, 1)
	assert.Equal(t, first, old[0].ID)
	assert.NotEqual(t, first, entry.ID)
}

func TestFiveWrongPasswordsLockTheAccount(t *testing.T) {
	s := newSite(t)
	for i := range 5 {
		record, err := s.api.SignInRecord(t.Context(), "olena")
		require.NoError(t, err)
		assert.False(t, record.Refused, "after %d failures", i)
		require.NoError(t, s.api.RecordFailedSignIn(t.Context(), s.olena.ID))
	}
	record, err := s.api.SignInRecord(t.Context(), "olena")
	require.NoError(t, err)
	assert.True(t, record.Refused)
}

func TestSessions(t *testing.T) {
	s := newSite(t)
	require.NoError(t, s.api.CreateSession(t.Context(), s.olena, "token-1", time.Now().Add(time.Hour), ""))
	user, err := s.api.SessionUser(t.Context(), "token-1")
	require.NoError(t, err)
	assert.Equal(t, s.olena, user)
	_, err = s.api.SessionUser(t.Context(), "token-2")
	require.ErrorIs(t, err, postgres.ErrNotFound)

	require.NoError(t, s.owner.DisableUser(t.Context(), "setup", "olena"))
	_, err = s.api.SessionUser(t.Context(), "token-1")
	require.ErrorIs(t, err, postgres.ErrNotFound, "disabling a user ends the sessions")

	require.NoError(t, s.api.CreateSession(t.Context(), s.petro, "token-3", time.Now().Add(200*time.Millisecond), ""))
	require.Eventually(t, func() bool {
		_, err := s.api.SessionUser(t.Context(), "token-3")
		return errors.Is(err, postgres.ErrNotFound)
	}, 3*time.Second, 50*time.Millisecond, "the session expires")
}

func TestAuditChainHoldsUnderConcurrentWriters(t *testing.T) {
	s := newSite(t)
	var wg sync.WaitGroup
	for range 30 {
		wg.Go(func() {
			assert.NoError(t, s.api.RecordAudit(t.Context(), audit.Entry{Actor: "olena", Action: audit.DetectionSearch,
				Reason: "case 17-2026", Details: audit.Details("plate", "AA1234BB", "a", "<&>"), RemoteIP: "10.0.0.7"}))
		})
	}
	wg.Wait()
	var v audit.Verifier
	require.NoError(t, s.api.EachAuditRecord(t.Context(), v.Check))
	seq, hash := v.Head()
	assert.EqualValues(t, 33, seq, "30 searches, a device and two users")
	head, err := s.api.AuditHead(t.Context())
	require.NoError(t, err)
	assert.Equal(t, audit.Head{Seq: seq, Hash: hash}, head)
}

func TestAuditLogOnlyGrows(t *testing.T) {
	s := newSite(t)
	for _, sql := range []string{`UPDATE audit_records SET actor = 'x'`, `DELETE FROM audit_records`, `TRUNCATE audit_records`} {
		require.ErrorContains(t, s.db.Exec(sql), "is not allowed", sql)
	}
	// The owner can switch the trigger off. The chain shows what was done then.
	require.NoError(t, s.db.Exec(`ALTER TABLE audit_records DISABLE TRIGGER audit_records_only_grow`))
	require.NoError(t, s.db.Exec(`UPDATE audit_records SET actor = 'nobody' WHERE seq = 2`))
	var v audit.Verifier
	var broken *audit.BrokenError
	require.ErrorAs(t, s.api.EachAuditRecord(t.Context(), v.Check), &broken)
	assert.EqualValues(t, 2, broken.Seq)
}

func TestOutboxPublishesCommittedChangesInOrder(t *testing.T) {
	s := newSite(t)
	entry := s.watch(t, "AA1234BB")
	for i := range 3 {
		s.see(t, entry, s.north, noon.Add(time.Duration(i)*time.Minute))
	}
	_, err := s.api.PublishOutbox(t.Context(), func([]postgres.OutboxMessage) error { return errors.New("NATS is away") })
	require.Error(t, err)

	var versions []int32
	count, err := s.api.PublishOutbox(t.Context(), func(messages []postgres.OutboxMessage) error {
		for _, m := range messages {
			var changed eventsv1.AlertChanged
			require.NoError(t, proto.Unmarshal(m.Payload, &changed))
			versions = append(versions, changed.GetVersion())
			assert.Equal(t, "alerts.v1."+s.north.String(), m.Subject)
			assert.Equal(t, "AA1234BB", changed.GetPlateWatched())
			assert.Equal(t, eventsv1.Priority_PRIORITY_HIGH, changed.GetPriority())
		}
		return nil
	})
	require.NoError(t, err)
	assert.Equal(t, 3, count)
	assert.Equal(t, []int32{1, 2, 3}, versions)
	count, err = s.api.PublishOutbox(t.Context(), func([]postgres.OutboxMessage) error { return nil })
	require.NoError(t, err)
	assert.Zero(t, count)
}

func TestAServiceWaitsForItsSchema(t *testing.T) {
	db := testenv.StartPostgres(t)
	for _, role := range []string{"cctv_ingest", "cctv_alerter", "cctv_recorder", "cctv_api", "cctv_centre", "cctv_uplink"} {
		require.NoError(t, db.Store(role).Ready(t.Context()), role)
	}
	api := db.Store("cctv_api")
	require.NoError(t, db.Exec(`INSERT INTO goose_db_version (version_id, is_applied) VALUES (99999, true)`))
	require.NoError(t, api.Ready(t.Context()), "after going back to an older version the schema is newer")
	require.NoError(t, db.Exec(`DELETE FROM goose_db_version WHERE version_id > 5`))
	require.ErrorContains(t, api.Ready(t.Context()), "has version 5 of the schema")
	require.NoError(t, db.Exec(`DROP TABLE goose_db_version`))
	require.Error(t, api.Ready(t.Context()))
}

func TestTheDatabaseRefusesWhatTheRulesForbid(t *testing.T) {
	s := newSite(t)
	s.see(t, s.watch(t, "AA1234BB"), s.north, noon)
	refused(t, s.db, map[string]string{
		"users_known_role":                    `UPDATE users SET role = 'root'`,
		"users_lower_case_login":              `UPDATE users SET login = 'Olena' WHERE login = 'olena'`,
		"watch_entries_normalised_plate":      `UPDATE watch_entries SET plate = 'aa 1234'`,
		"watch_entries_have_a_reason":         `UPDATE watch_entries SET reason = '          '`,
		"watch_entries_known_priority":        `UPDATE watch_entries SET priority = 'urgent'`,
		"watch_entries_expire_after_creation": `UPDATE watch_entries SET expires_at = created_at`,
		"watch_entries_removed_by_someone":    `UPDATE watch_entries SET removed_at = now()`,
		"alerts_known_status":                 `UPDATE alerts SET status = 'done'`,
		"alerts_known_outcome":                `UPDATE alerts SET status = 'closed', closed_at = now(), closed_by = (SELECT id FROM users LIMIT 1), outcome = 'maybe'`,
		"alerts_seen_in_order":                `UPDATE alerts SET last_seen_at = first_seen_at - interval '1 s'`,
		"alerts_acknowledged_by_someone":      `UPDATE alerts SET status = 'acknowledged'`,
		"alerts_closed_with_an_outcome":       `UPDATE alerts SET status = 'closed'`,
		"alert_sightings_count_once":          `INSERT INTO alert_sightings SELECT * FROM alert_sightings`,
		"sessions_expire_after_start":         `INSERT INTO sessions (token_hash, user_id, expires_at) SELECT 'x', id, now() - interval '1 s' FROM users LIMIT 1`,
		"audit_records_sha256":                `INSERT INTO audit_records SELECT seq + 1000, at, actor, action, object, reason, details, remote_ip, prev_hash, 'short' FROM audit_records LIMIT 1`,
	})
}

func refused(t *testing.T, db *testenv.Postgres, statements map[string]string) {
	t.Helper()
	for constraint, sql := range statements {
		var pgErr *pgconn.PgError
		if assert.ErrorAs(t, db.Exec(sql), &pgErr, constraint) {
			assert.Equal(t, constraint, pgErr.ConstraintName)
		}
	}
}

func TestEachServiceHasOnlyItsRights(t *testing.T) {
	s := newSite(t)
	ingest := s.db.Store("cctv_ingest")
	devices, err := ingest.ActiveDevices(t.Context())
	require.NoError(t, err)
	require.Len(t, devices, 1)
	assert.ElementsMatch(t, []uuid.UUID{s.north, s.south}, devices[0].Cameras)

	denied := func(err error) bool { return err != nil && strings.Contains(err.Error(), "permission denied") }
	_, err = ingest.SignInRecord(t.Context(), "olena")
	assert.True(t, denied(err), "ingest reads users: %v", err)
	_, err = ingest.WatchedPlates(t.Context())
	assert.True(t, denied(err), "ingest reads the watchlist: %v", err)
	_, err = s.alerter.SignInRecord(t.Context(), "olena")
	assert.True(t, denied(err), "the alerter reads users: %v", err)
	err = s.api.DisableUser(t.Context(), "api", "olena")
	assert.True(t, denied(err), "the API disables users: %v", err)
	_, err = s.api.AddDevice(t.Context(), "api", "rogue", "key", nil, 10)
	assert.True(t, denied(err), "the API adds devices: %v", err)
}

func TestADiagnosisNamesNobody(t *testing.T) {
	s := newSite(t)
	s.watch(t, "AA1234BB")
	// PostgreSQL shows the last query of every connection to the owner.
	conn, err := pgx.Connect(t.Context(), s.db.OwnerURL())
	require.NoError(t, err)
	defer conn.Close(t.Context())
	_, err = conn.Exec(t.Context(), "SELECT 'AA1234BB'")
	require.NoError(t, err)

	found, err := s.owner.Diagnose(t.Context())
	require.NoError(t, err)
	text, err := json.Marshal(found)
	require.NoError(t, err)
	assert.Contains(t, string(text), "watch_entries")
	for _, private := range []string{"AA1234BB", "olena", "gate server"} {
		assert.NotContains(t, string(text), private)
	}
}

func TestTheNewestBackup(t *testing.T) {
	s := newSite(t)
	require.NoError(t, s.owner.EnsureInstallation(t.Context(), "setup"))
	at, made, err := s.api.NewestBackup(t.Context())
	require.NoError(t, err)
	assert.False(t, made)
	assert.WithinDuration(t, time.Now(), at, time.Minute, "without a backup it is when the platform was set up")

	for _, snapshot := range []string{"first", "second"} {
		require.NoError(t, s.owner.RecordAudit(t.Context(), audit.Entry{Actor: "cctvctl", Action: audit.BackupMade, Object: snapshot}))
	}
	records, err := s.owner.AuditRecords(t.Context(), postgres.AuditFilter{Limit: 1})
	require.NoError(t, err)
	at, made, err = s.api.NewestBackup(t.Context())
	require.NoError(t, err)
	assert.True(t, made)
	assert.Equal(t, records[0].At.UTC(), at.UTC())
}
