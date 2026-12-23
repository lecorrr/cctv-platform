//go:build integration

package postgres_test

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lecorrr/cctv-platform/internal/audit"
	"github.com/lecorrr/cctv-platform/internal/licence"
	"github.com/lecorrr/cctv-platform/internal/postgres"
)

func (s *site) record(t *testing.T) (licence.Record, licence.Usage) {
	t.Helper()
	r, usage, err := s.api.LicenceRecord(t.Context())
	require.NoError(t, err)
	return r, usage
}

func terms(t *testing.T, installation uuid.UUID, cameras int, features ...licence.Feature) licence.Terms {
	t.Helper()
	granted, err := licence.NewTerms(installation, "Bridge", time.Now(), time.Now().AddDate(1, 0, 0), cameras, features)
	require.NoError(t, err)
	return granted
}

// At a later time than now, as after a clock that ran ahead.
const aheadOfTime = `
	INSERT INTO audit_records SELECT seq + 1, now() + interval '100 days', actor, action, 'x', '', NULL, '', hash, sha256(hash)
	FROM audit_records ORDER BY seq DESC LIMIT 1`

func TestAnInstallationIsMadeOnce(t *testing.T) {
	s := newSite(t)
	for range 2 {
		require.NoError(t, s.owner.EnsureInstallation(t.Context(), "setup"))
	}
	first, _ := s.record(t)
	assert.NotEqual(t, uuid.Nil, first.Installation)
	assert.WithinDuration(t, time.Now(), first.SetUpAt, time.Minute)
	assert.Empty(t, first.Text)
	made, err := s.owner.AuditRecords(t.Context(), postgres.AuditFilter{Action: string(audit.InstallationMade), Limit: 10})
	require.NoError(t, err)
	require.Len(t, made, 1)
	assert.Equal(t, first.Installation.String(), made[0].Object)

	require.NoError(t, s.db.Exec(`DELETE FROM installation`))
	require.NoError(t, s.owner.EnsureInstallation(t.Context(), "setup"))
	second, _ := s.record(t)
	assert.NotEqual(t, first.Installation, second.Installation)
	assert.Equal(t, first.SetUpAt, second.SetUpAt, "a new id does not start a new trial")
}

func TestTheCameraLimitHoldsUnderPressure(t *testing.T) {
	s := newSite(t)
	const limit = 5
	// The lock of the audit log is taken, so that all of them get as far as they can before the first one commits.
	conn, err := pgx.Connect(t.Context(), s.db.OwnerURL())
	require.NoError(t, err)
	defer conn.Close(context.WithoutCancel(t.Context()))
	_, err = conn.Exec(t.Context(), `SELECT pg_advisory_lock(7301001)`)
	require.NoError(t, err)

	var added atomic.Int32
	var group sync.WaitGroup
	for i := range 10 {
		group.Go(func() {
			name := fmt.Sprint("server ", i)
			_, err := s.owner.AddDevice(t.Context(), "admin", name, name, []postgres.NewCamera{{Name: "camera of " + name, Group: "north"}}, limit)
			if err == nil {
				added.Add(1)
			} else {
				assert.ErrorIs(t, err, postgres.ErrTooManyCameras) //nolint:testifylint // require must not stop another goroutine
			}
		})
	}
	const waiting = `SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND wait_event = 'advisory'`
	require.Eventually(t, func() bool {
		var count int
		s.db.Value(&count, waiting)
		return count >= 4 // as many as the pool has connections
	}, 4*time.Second, 10*time.Millisecond)
	_, err = conn.Exec(t.Context(), `SELECT pg_advisory_unlock(7301001)`)
	require.NoError(t, err)
	group.Wait()
	assert.EqualValues(t, limit-2, added.Load(), "two were there before")
	require.NoError(t, s.owner.EnsureInstallation(t.Context(), "setup"))
	_, usage := s.record(t)
	assert.Equal(t, licence.Usage{Cameras: limit}, usage)

	require.NoError(t, s.owner.RevokeDevice(t.Context(), "admin", "gate server"))
	_, usage = s.record(t)
	assert.Equal(t, limit-2, usage.Cameras, "the cameras of a revoked device do not count")
	_, err = s.owner.AddDevice(t.Context(), "admin", "another", "another", []postgres.NewCamera{{Name: "x", Group: "north"}}, limit)
	require.NoError(t, err)
	require.ErrorIs(t, s.owner.RestoreDevice(t.Context(), "admin", "gate server", "new", limit), postgres.ErrTooManyCameras, "its places are taken")
}

func TestInstallingALicence(t *testing.T) {
	s := newSite(t)
	require.NoError(t, s.owner.EnsureInstallation(t.Context(), "setup"))
	s.connect(t, "north 1", "sealed")
	r, _ := s.record(t)
	for name, unfit := range map[string]licence.Terms{"one camera too few": terms(t, r.Installation, 1, licence.Video), "without video": terms(t, r.Installation, 10)} {
		require.ErrorIs(t, s.owner.InstallLicence(t.Context(), "admin", unfit, "text"), licence.ErrNotCovered, name)
	}
	r, usage := s.record(t)
	assert.Empty(t, r.Text, "nothing is left of a licence that was refused")
	assert.Equal(t, licence.Usage{Cameras: 2, WithVideo: 1}, usage)

	first := terms(t, r.Installation, 2, licence.Video)
	require.NoError(t, s.owner.InstallLicence(t.Context(), "admin", first, "first"))
	r, _ = s.record(t)
	assert.Equal(t, "first", r.Text)
	assert.WithinDuration(t, time.Now(), r.LatestAt, time.Minute)

	require.NoError(t, s.owner.MakeCentre(t.Context(), "admin", postgres.Centre{Address: "x:1", Certificate: []byte("x"), PrivateKey: []byte("x")}))
	_, usage = s.record(t)
	assert.True(t, usage.Exchange)
	require.ErrorIs(t, s.owner.InstallLicence(t.Context(), "admin", terms(t, r.Installation, 10, licence.Video), "text"), licence.ErrNotCovered, "it is a centre")
	require.NoError(t, s.db.Exec(`DELETE FROM centre`))

	require.NoError(t, s.db.Exec(aheadOfTime))
	require.NoError(t, s.owner.InstallLicence(t.Context(), "admin", first, "first"))
	r, _ = s.record(t)
	assert.Greater(t, time.Until(r.LatestAt), 99*24*time.Hour, "installing the same one again does not make the log forget")
	require.NoError(t, s.owner.InstallLicence(t.Context(), "admin", terms(t, r.Installation, 2, licence.Video), "second"))
	r, _ = s.record(t)
	assert.Equal(t, "second", r.Text)
	assert.WithinDuration(t, time.Now(), r.LatestAt, time.Minute, "a new one from the vendor does")
}

func TestOnlyTheAdministratorInstallsALicence(t *testing.T) {
	s := newSite(t)
	require.NoError(t, s.owner.EnsureInstallation(t.Context(), "setup"))
	r, _ := s.record(t)
	err := s.api.InstallLicence(t.Context(), "api", terms(t, r.Installation, 9999, licence.Video), "text")
	assert.True(t, err != nil && strings.Contains(err.Error(), "permission denied"), "%v", err)
}
