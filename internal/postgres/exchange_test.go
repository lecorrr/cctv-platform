//go:build integration

package postgres_test

import (
	"context"
	"crypto/sha256"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lecorrr/cctv-platform/internal/alert"
	"github.com/lecorrr/cctv-platform/internal/audit"
	"github.com/lecorrr/cctv-platform/internal/exchange"
	"github.com/lecorrr/cctv-platform/internal/postgres"
)

// centre is an installation that has one site, kyiv. olena may see it and petro may not.
type centre struct {
	*site
	centre *postgres.Store
	kyiv   uuid.UUID
}

func newCentre(t *testing.T) *centre {
	t.Helper()
	c := &centre{site: newSite(t)}
	c.centre = c.db.Store("cctv_centre")
	require.NoError(t, c.owner.MakeCentre(t.Context(), "admin", postgres.Centre{Address: "centre:8483", Certificate: []byte("certificate"), PrivateKey: []byte("sealed")}))
	var err error
	c.kyiv, err = c.owner.AddSite(t.Context(), "admin", "north", sha256.Sum256([]byte("kyiv")))
	require.NoError(t, err)
	return c
}

func (c *centre) share(t *testing.T, plate string) uuid.UUID {
	t.Helper()
	entry, err := c.api.AddWatchEntry(t.Context(), c.olena, "", postgres.NewWatchEntry{Plate: plate, Reason: "wanted, case 5-2026", Priority: alert.High, Shared: true})
	require.NoError(t, err)
	assert.True(t, entry.Shared)
	return entry.ID
}

// joined is a site that belongs to a centre.
type joined struct {
	*site
	uplink *postgres.Store
}

func newJoined(t *testing.T) *joined {
	t.Helper()
	s := &joined{site: newSite(t)}
	s.uplink = s.db.Store("cctv_uplink")
	require.NoError(t, s.owner.JoinCentre(t.Context(), "admin", postgres.Uplink{SiteID: uuid.New(), SiteName: "Kyiv", Address: "centre:8483",
		Authority: []byte("ca"), Certificate: []byte("certificate"), PrivateKey: []byte("sealed")}))
	return s
}

// read does what a site does over the network. It returns how many changes came.
func (s *joined) read(t *testing.T, from *centre) int {
	t.Helper()
	link, err := s.uplink.Uplink(t.Context())
	require.NoError(t, err)
	entries, upTo, err := from.centre.SharedEntries(t.Context(), link.List, 100)
	require.NoError(t, err)
	refused, err := s.uplink.ReceiveWatchlist(t.Context(), entries, link.List.Seq == 0, upTo)
	require.NoError(t, err)
	assert.Zero(t, refused)
	return len(entries)
}

func (s *joined) watched(t *testing.T) []string {
	t.Helper()
	entries, err := s.alerter.WatchedPlates(t.Context())
	require.NoError(t, err)
	var plates []string
	for _, e := range entries {
		plates = append(plates, e.Plate)
	}
	return slices.Sorted(slices.Values(plates))
}

func TestAPlateOfTheCentreAtASite(t *testing.T) {
	c, s := newCentre(t), newJoined(t)
	c.watch(t, "KA0001AA") // for the centre alone
	wanted := c.share(t, "AA1234BB")
	own := s.watch(t, "AA1234BB")
	assert.Equal(t, 1, s.read(t, c))
	assert.Zero(t, s.read(t, c), "nothing new")
	assert.Equal(t, []string{"AA1234BB", "AA1234BB"}, s.watched(t), "each for its own reason")

	list, err := s.api.WatchEntries(t.Context(), postgres.WatchEntryFilter{Limit: 10})
	require.NoError(t, err)
	at := slices.IndexFunc(list, func(e postgres.WatchEntry) bool { return e.ID == wanted })
	require.GreaterOrEqual(t, at, 0)
	assert.True(t, list[at].FromCentre)
	assert.False(t, list[at].Shared)
	assert.Equal(t, "olena", list[at].CreatedBy)
	assert.Equal(t, "wanted, case 5-2026", list[at].Reason)
	require.ErrorIs(t, s.api.RemoveWatchEntry(t.Context(), s.olena, "", wanted), postgres.ErrConflict, "only the centre removes it")

	require.NoError(t, s.api.RemoveWatchEntry(t.Context(), s.olena, "", own))
	assert.Equal(t, []string{"AA1234BB"}, s.watched(t), "that of the centre stays")
	require.NoError(t, c.api.RemoveWatchEntry(t.Context(), c.olena, "", wanted))
	assert.Equal(t, 1, s.read(t, c))
	assert.Empty(t, s.watched(t))

	received, err := s.owner.AuditRecords(t.Context(), postgres.AuditFilter{Action: string(audit.WatchlistReceived), Limit: 10})
	require.NoError(t, err)
	require.Len(t, received, 2)
	assert.JSONEq(t, `{"added": [], "removed": ["AA1234BB"]}`, string(received[0].Details))
	assert.JSONEq(t, `{"added": ["AA1234BB"], "removed": []}`, string(received[1].Details))
}

func TestOnlyACentreSharesPlates(t *testing.T) {
	s := newSite(t)
	_, err := s.api.AddWatchEntry(t.Context(), s.olena, "", postgres.NewWatchEntry{Plate: "AA1234BB", Reason: "wanted, case 5-2026", Priority: alert.High, Shared: true})
	require.ErrorIs(t, err, postgres.ErrConflict)
	list, err := s.api.WatchEntries(t.Context(), postgres.WatchEntryFilter{Limit: 10})
	require.NoError(t, err)
	assert.Empty(t, list)
}

func TestAnEntryThatIsOverIsSentWithoutItsContents(t *testing.T) {
	c, s := newCentre(t), newJoined(t)
	removed, expired := c.share(t, "AA0001AA"), c.share(t, "AA0002AA")
	require.NoError(t, c.api.RemoveWatchEntry(t.Context(), c.olena, "", removed))
	require.NoError(t, c.db.Exec(`UPDATE watch_entries SET created_at = now() - interval '2 h', expires_at = now() - interval '1 h' WHERE id = $1`, expired))
	entries, _, err := c.centre.SharedEntries(t.Context(), audit.Head{}, 10)
	require.NoError(t, err)
	assert.ElementsMatch(t, []exchange.Entry{{ID: removed}, {ID: expired}}, entries)
	s.read(t, c)
	assert.Empty(t, s.watched(t))

	// The plate is free again at the centre, and the site takes the new entry beside the old one.
	c.share(t, "AA0002AA")
	assert.Equal(t, 1, s.read(t, c))
	assert.Equal(t, []string{"AA0002AA"}, s.watched(t))
}

// Two changes that commit at the same moment must not hide one another from a site that reads in between.
func TestASiteMissesNoChange(t *testing.T) {
	c := newCentre(t)
	done, stop := context.WithCancel(t.Context())
	seen := map[uuid.UUID]bool{}
	reader := sync.WaitGroup{}
	reader.Go(func() {
		var at audit.Head
		for last := false; !last; {
			last = done.Err() != nil // once more after the last writer
			entries, upTo, err := c.centre.SharedEntries(t.Context(), at, 3)
			if !assert.NoError(t, err) { //nolint:testifylint // require must not stop another goroutine
				return
			}
			for _, e := range entries {
				assert.False(t, seen[e.ID], "it came twice")
				seen[e.ID] = true
			}
			at, last = upTo, last && len(entries) == 0
		}
	})
	var writers sync.WaitGroup
	for w := range 8 {
		writers.Go(func() {
			for i := range 15 {
				_, err := c.api.AddWatchEntry(t.Context(), c.olena, "", postgres.NewWatchEntry{
					Plate: fmt.Sprintf("AA%d%03dBB", w, i), Reason: "wanted, case 5-2026", Priority: alert.High, Shared: true})
				assert.NoError(t, err) //nolint:testifylint // require must not stop another goroutine
			}
		})
	}
	writers.Wait()
	stop()
	reader.Wait()
	assert.Len(t, seen, 8*15)
}

func TestASiteNeverLetsTheCentreTouchItsOwnEntries(t *testing.T) {
	s := newJoined(t)
	own := s.watch(t, "AA1234BB")
	watched := exchange.Watched{Plate: "KA0001AA", Reason: "wanted, case 5-2026", Priority: alert.High, AddedBy: "olena", AddedAt: noon}
	removed := s.watch(t, "AA0001AA")
	require.NoError(t, s.api.RemoveWatchEntry(t.Context(), s.olena, "", removed))
	for _, e := range []exchange.Entry{{ID: own, Watched: &watched}, {ID: own}, {ID: removed, Watched: &watched}} {
		refused, err := s.uplink.ReceiveWatchlist(t.Context(), []exchange.Entry{e}, true, audit.Head{Seq: 1, Hash: []byte("x")})
		require.NoError(t, err)
		assert.Zero(t, refused)
		assert.Equal(t, []string{"AA1234BB"}, s.watched(t))
	}
}

func TestABadEntryDoesNotStopTheOthers(t *testing.T) {
	s := newJoined(t)
	entry := func(plate, reason string) exchange.Entry {
		return exchange.Entry{ID: uuid.New(), Watched: &exchange.Watched{Plate: plate, Reason: reason, Priority: alert.High, AddedBy: "olena", AddedAt: noon}}
	}
	refused, err := s.uplink.ReceiveWatchlist(t.Context(), []exchange.Entry{
		entry("AA0001AA", "wanted, case 5-2026"), entry("not a plate", "wanted, case 5-2026"), entry("AA0002AA", "short"), entry("AA0003AA", "wanted, case 6-2026"),
	}, false, audit.Head{Seq: 9, Hash: []byte("hash")})
	require.NoError(t, err)
	assert.Equal(t, 2, refused)
	assert.Equal(t, []string{"AA0001AA", "AA0003AA"}, s.watched(t))
	link, err := s.uplink.Uplink(t.Context())
	require.NoError(t, err)
	assert.Equal(t, audit.Head{Seq: 9, Hash: []byte("hash")}, link.List, "and they do not come again")
}

// rollBack takes a centre back to an earlier record of its audit log, as a backup or a snapshot of its disk would.
func (c *centre) rollBack(t *testing.T, seq int64) {
	t.Helper()
	for _, sql := range []string{
		`ALTER TABLE audit_records DISABLE TRIGGER audit_records_only_grow`,
		`DELETE FROM site_alerts WHERE received_at > (SELECT at FROM audit_records WHERE seq = $1)`,
		`DELETE FROM watch_entries WHERE shared_revision > $1`,
		`DELETE FROM audit_records WHERE seq > $1`,
	} {
		args := []any{seq}
		if !strings.Contains(sql, "$1") {
			args = nil
		}
		require.NoError(t, c.db.Exec(sql, args...), sql)
	}
}

func TestTheCentreWasRestoredFromABackup(t *testing.T) {
	c, s := newCentre(t), newJoined(t)
	c.share(t, "AA0001AA")
	backup, err := c.owner.AuditHead(t.Context())
	require.NoError(t, err)
	c.share(t, "AA0002AA")
	s.read(t, c)
	assert.Equal(t, []string{"AA0001AA", "AA0002AA"}, s.watched(t))

	c.rollBack(t, backup.Seq)
	link, err := s.uplink.Uplink(t.Context())
	require.NoError(t, err)
	_, _, err = c.centre.SharedEntries(t.Context(), link.List, 10)
	require.ErrorIs(t, err, exchange.ErrStartOver)
	c.share(t, "AA0003AA") // it gets the number that the lost entry had
	_, _, err = c.centre.SharedEntries(t.Context(), link.List, 10)
	require.ErrorIs(t, err, exchange.ErrStartOver, "the same number, but another record")

	entries, upTo, err := c.centre.SharedEntries(t.Context(), audit.Head{}, 10)
	require.NoError(t, err)
	_, err = s.uplink.ReceiveWatchlist(t.Context(), entries, true, upTo)
	require.NoError(t, err)
	assert.Equal(t, []string{"AA0001AA", "AA0003AA"}, s.watched(t))
	assert.Zero(t, s.read(t, c), "and from here on it goes as before")
}

func (s *joined) waiting(t *testing.T) []exchange.Alert {
	t.Helper()
	alerts, err := s.uplink.AlertsForCentre(t.Context(), 100)
	require.NoError(t, err)
	count, err := s.uplink.CountAlertsForCentre(t.Context())
	require.NoError(t, err)
	assert.Equal(t, len(alerts), count)
	return alerts
}

// report does what a site does over the network.
func (s *joined) report(t *testing.T, to *centre) error {
	t.Helper()
	alerts := s.waiting(t)
	link, err := s.uplink.Uplink(t.Context())
	require.NoError(t, err)
	refused, err := to.centre.StoreSiteAlerts(t.Context(), to.kyiv, alerts, link.Confirmed)
	if err != nil {
		return err
	}
	assert.Empty(t, refused)
	var confirmed []exchange.AlertVersion
	for _, a := range alerts {
		confirmed = append(confirmed, exchange.AlertVersion{ID: a.ID, Version: a.Version})
	}
	require.NotEmpty(t, confirmed)
	require.NoError(t, s.uplink.ConfirmAlerts(t.Context(), confirmed, &confirmed[len(confirmed)-1]))
	return nil
}

func (c *centre) siteAlerts(t *testing.T, user postgres.User) []postgres.SiteAlert {
	t.Helper()
	alerts, err := c.api.SiteAlerts(t.Context(), user.ID, postgres.SiteAlertFilter{Limit: 100})
	require.NoError(t, err)
	return alerts
}

func TestAnAlertForTheCentre(t *testing.T) {
	c, s := newCentre(t), newJoined(t)
	wanted := c.share(t, "AA1234BB")
	s.read(t, c)
	s.see(t, s.watch(t, "KA0001AA"), s.north, noon) // no business of the centre
	assert.Empty(t, s.waiting(t))
	s.see(t, wanted, s.north, noon)
	s.see(t, wanted, s.north, noon.Add(time.Minute))
	waiting := s.waiting(t)
	require.Len(t, waiting, 1, "however often it changes, it waits once")
	assert.Equal(t, 2, waiting[0].Version)
	require.NoError(t, s.report(t, c))
	assert.Empty(t, s.waiting(t))

	require.Len(t, c.siteAlerts(t, c.olena), 1)
	assert.Empty(t, c.siteAlerts(t, c.petro), "he does not see this site")
	got := c.siteAlerts(t, c.olena)[0]
	assert.Equal(t, "north", got.SiteName)
	assert.Equal(t, "north 1", got.CameraName)
	assert.Equal(t, "AA1234BB", got.PlateWatched)
	assert.Equal(t, "wanted, case 5-2026", got.Reason)
	assert.Equal(t, alert.New, got.Status)
	assert.Equal(t, 2, got.Sightings)
	_, err := c.api.SiteAlert(t.Context(), c.petro.ID, c.kyiv, got.ID)
	require.ErrorIs(t, err, postgres.ErrNotFound)

	_, err = s.api.AcknowledgeAlert(t.Context(), s.olena, "", got.ID)
	require.NoError(t, err)
	_, err = s.api.CloseAlert(t.Context(), s.olena, "", got.ID, "confirmed", "handed over")
	require.NoError(t, err)
	require.NoError(t, s.report(t, c))
	got, err = c.api.SiteAlert(t.Context(), c.olena.ID, c.kyiv, got.ID)
	require.NoError(t, err)
	assert.Equal(t, alert.Closed, got.Status)
	assert.Equal(t, "olena", *got.HandledBy)
	assert.Equal(t, "handed over", got.Note)
	assert.EqualValues(t, "confirmed", *got.Outcome)

	var announced []string
	_, err = c.centre.PublishOutbox(t.Context(), func(messages []postgres.OutboxMessage) error {
		for _, m := range messages {
			assert.Equal(t, alert.SiteSubject(c.kyiv), m.Subject)
			assert.True(t, alert.IsFromSite(m.Subject))
			from, id, err := alert.DecodeSiteAlert(m.Payload)
			require.NoError(t, err)
			assert.Equal(t, []uuid.UUID{c.kyiv, got.ID}, []uuid.UUID{from, id})
			announced = append(announced, m.MessageID)
		}
		return nil
	})
	require.NoError(t, err)
	assert.Equal(t, []string{alert.SiteMessageID(c.kyiv, got.ID, 2), alert.SiteMessageID(c.kyiv, got.ID, 4)}, announced)
}

func TestTheNewestStateOfAnAlertStays(t *testing.T) {
	c, s := newCentre(t), newJoined(t)
	wanted := c.share(t, "AA1234BB")
	s.read(t, c)
	s.see(t, wanted, s.north, noon)
	first := s.waiting(t)
	s.see(t, wanted, s.north, noon.Add(time.Minute))
	second := s.waiting(t)
	for _, alerts := range [][]exchange.Alert{second, first, second, first} { // late, and more than once
		_, err := c.centre.StoreSiteAlerts(t.Context(), c.kyiv, alerts, nil)
		require.NoError(t, err)
	}
	got := c.siteAlerts(t, c.olena)
	require.Len(t, got, 1)
	assert.Equal(t, 2, got[0].Version)
	assert.Equal(t, 2, got[0].Sightings)
	count, err := c.centre.PublishOutbox(t.Context(), func([]postgres.OutboxMessage) error { return nil })
	require.NoError(t, err)
	assert.Equal(t, 1, count, "what changes nothing is not announced")

	// It changed at the site while the answer was on its way.
	require.NoError(t, s.uplink.ConfirmAlerts(t.Context(), []exchange.AlertVersion{{ID: first[0].ID, Version: 1}}, nil))
	assert.Len(t, s.waiting(t), 1)
}

func TestTheCentreLostAlerts(t *testing.T) {
	c, s := newCentre(t), newJoined(t)
	wanted := c.share(t, "AA1234BB")
	s.read(t, c)
	backup, err := c.owner.AuditHead(t.Context())
	require.NoError(t, err)
	s.see(t, wanted, s.north, noon)
	require.NoError(t, s.report(t, c))
	c.rollBack(t, backup.Seq)
	s.see(t, wanted, s.south, noon)

	require.ErrorIs(t, s.report(t, c), exchange.ErrStartOver)
	assert.Empty(t, c.siteAlerts(t, c.olena), "nothing is stored until all of them come")
	require.NoError(t, s.uplink.SendAllAlertsAgain(t.Context()))
	require.NoError(t, s.report(t, c))
	assert.Len(t, c.siteAlerts(t, c.olena), 2)
}

func TestABadAlertDoesNotStopTheOthers(t *testing.T) {
	c := newCentre(t)
	good := exchange.Alert{ID: uuid.New(), Version: 1, WatchEntryID: c.share(t, "AA1234BB"), CameraName: "x", PlateRead: "AA1234BB",
		Status: alert.New, Sightings: 1, FirstSeenAt: noon, LastSeenAt: noon}
	unknown, zero, outcome, another := good, good, good, good
	unknown.ID, unknown.WatchEntryID = uuid.New(), uuid.New()
	zero.ID, zero.Version = uuid.New(), 0
	outcome.ID, outcome.Outcome = uuid.New(), new(alert.Outcome("maybe"))
	another.ID = uuid.New()
	refused, err := c.centre.StoreSiteAlerts(t.Context(), c.kyiv, []exchange.Alert{unknown, good, zero, outcome, another}, nil)
	require.NoError(t, err)
	var ids []uuid.UUID
	for _, r := range refused {
		ids = append(ids, r.ID)
		assert.NotEmpty(t, r.Problem)
	}
	assert.Equal(t, []uuid.UUID{unknown.ID, zero.ID, outcome.ID}, ids)
	assert.Len(t, c.siteAlerts(t, c.olena), 2)
}

func TestTheAuditLogOfASiteIsWatched(t *testing.T) {
	c := newCentre(t)
	status := exchange.Status{SentAt: noon.Add(3 * time.Second), Version: "v0.4.0", Cameras: 12, CamerasRecorded: 3, CamerasOffline: 1, Licence: "valid", CertificateUntil: noon}
	look := func(newest, shown audit.Head) (int64, postgres.Site) {
		t.Helper()
		status.AuditNewest, status.AuditShown = newest, shown
		asks, err := c.centre.StoreSiteStatus(t.Context(), c.kyiv, noon, status)
		require.NoError(t, err)
		sites, err := c.api.VisibleSites(t.Context(), c.olena.ID)
		require.NoError(t, err)
		require.Len(t, sites, 1)
		return asks, sites[0]
	}
	head := func(seq int64, hash string) audit.Head { return audit.Head{Seq: seq, Hash: []byte(hash)} }

	asks, got := look(head(5, "five"), audit.Head{})
	assert.EqualValues(t, 5, asks)
	assert.Equal(t, []int{12, 3, 1}, []int{*got.Cameras, *got.CamerasRecorded, *got.CamerasOffline})
	assert.Equal(t, 3*time.Second, *got.ClockAhead)
	assert.Empty(t, *got.AuditProblem)
	assert.True(t, got.Online(noon.Add(time.Minute)))
	assert.False(t, got.Online(noon.Add(2*time.Minute)))
	asks, _ = look(head(8, "eight"), head(5, "five"))
	assert.EqualValues(t, 8, asks)

	for range 2 { // it stays wrong, and is written down once
		asks, got = look(head(9, "nine"), head(8, "another"))
		assert.EqualValues(t, 8, asks)
		assert.Contains(t, *got.AuditProblem, "record 8")
	}
	_, got = look(head(10, "ten"), audit.Head{})
	assert.Contains(t, *got.AuditProblem, "record 8", "a restart of the site does not wipe it away")
	broken, err := c.owner.AuditRecords(t.Context(), postgres.AuditFilter{Action: string(audit.SiteLogBroken), Limit: 10})
	require.NoError(t, err)
	require.Len(t, broken, 1)
	assert.Equal(t, c.kyiv.String(), broken[0].Object)

	require.NoError(t, c.owner.AcceptSiteLog(t.Context(), "admin", "north"))
	asks, got = look(head(4, "four"), audit.Head{})
	assert.EqualValues(t, 4, asks)
	assert.Empty(t, *got.AuditProblem)
	require.ErrorIs(t, c.owner.AcceptSiteLog(t.Context(), "admin", "Lviv"), postgres.ErrNotFound)

	petro, err := c.api.VisibleSites(t.Context(), c.petro.ID)
	require.NoError(t, err)
	assert.Empty(t, petro)
}

func TestAddingAndRemovingSites(t *testing.T) {
	c := newCentre(t)
	require.ErrorIs(t, c.owner.MakeCentre(t.Context(), "admin", postgres.Centre{Address: "x:1", Certificate: []byte("x"), PrivateKey: []byte("x")}), postgres.ErrConflict)
	kyiv, lviv := sha256.Sum256([]byte("kyiv")), sha256.Sum256([]byte("lviv"))
	_, err := c.owner.AddSite(t.Context(), "admin", "Lviv", kyiv)
	require.ErrorIs(t, err, postgres.ErrConflict, "one key is one site")
	_, err = c.owner.AddSite(t.Context(), "admin", "north", lviv)
	require.ErrorIs(t, err, postgres.ErrConflict, "the name is taken")

	found, name, err := c.centre.SiteByKey(t.Context(), kyiv)
	require.NoError(t, err)
	assert.Equal(t, c.kyiv, found)
	assert.Equal(t, "north", name)
	require.NoError(t, c.owner.RemoveSite(t.Context(), "admin", "north"))
	require.ErrorIs(t, c.owner.RemoveSite(t.Context(), "admin", "north"), postgres.ErrNotFound)
	_, _, err = c.centre.SiteByKey(t.Context(), kyiv)
	require.ErrorIs(t, err, postgres.ErrNotFound)
	again, err := c.owner.AddSite(t.Context(), "admin", "north", lviv)
	require.NoError(t, err, "the name is free again")
	sites, err := c.owner.Sites(t.Context())
	require.NoError(t, err)
	require.Len(t, sites, 1)
	assert.Equal(t, again, sites[0].ID)
	assert.False(t, sites[0].Online(time.Now()), "it has never called")
}

func TestJoiningAndLeaving(t *testing.T) {
	c, s := newCentre(t), newJoined(t)
	wanted := c.share(t, "AA1234BB")
	s.read(t, c)
	s.see(t, wanted, s.north, noon)
	own := s.watch(t, "KA0001AA")

	require.NoError(t, s.owner.RequestUplink(t.Context(), []byte("another key")))
	link, err := s.uplink.Uplink(t.Context())
	require.NoError(t, err)
	assert.Equal(t, []byte("sealed"), link.PrivateKey, "a new request does not touch the connection")
	assert.True(t, link.Searches)
	next := postgres.Uplink{SiteID: uuid.New(), SiteName: "Kyiv", Address: "another:8483", Authority: []byte("ca"), Certificate: []byte("c"), PrivateKey: []byte("another key")}
	require.ErrorIs(t, s.owner.JoinCentre(t.Context(), "admin", next), postgres.ErrConflict)
	require.NoError(t, s.owner.AllowCentreSearches(t.Context(), "admin", false))
	link, err = s.uplink.Uplink(t.Context())
	require.NoError(t, err)
	assert.False(t, link.Searches)

	require.NoError(t, s.owner.LeaveCentre(t.Context(), "admin"))
	_, err = s.uplink.Uplink(t.Context())
	require.ErrorIs(t, err, postgres.ErrNotFound)
	require.ErrorIs(t, s.owner.LeaveCentre(t.Context(), "admin"), postgres.ErrNotFound)
	require.ErrorIs(t, s.owner.AllowCentreSearches(t.Context(), "admin", true), postgres.ErrNotFound)
	assert.Equal(t, []string{"KA0001AA"}, s.watched(t))
	assert.Empty(t, s.waiting(t))
	assert.Len(t, s.alerts(t, s.olena), 1, "the alert stays at the site")

	key, err := s.owner.RequestedKey(t.Context())
	require.NoError(t, err)
	assert.Equal(t, []byte("another key"), key)
	require.NoError(t, s.owner.JoinCentre(t.Context(), "admin", next))
	_, err = s.owner.RequestedKey(t.Context())
	require.ErrorIs(t, err, postgres.ErrNotFound, "a request is answered once")
	assert.Equal(t, 1, s.read(t, c), "the list comes from the beginning")
	assert.Equal(t, []string{"AA1234BB", "KA0001AA"}, s.watched(t))
	require.NoError(t, s.api.RemoveWatchEntry(t.Context(), s.olena, "", own))
}

func TestTheDatabaseRefusesABadExchange(t *testing.T) {
	c, s := newCentre(t), newJoined(t)
	wanted := c.share(t, "AA1234BB")
	s.read(t, c)
	s.see(t, wanted, s.north, noon)
	s.watch(t, "KA0001AA")
	require.NoError(t, s.report(t, c))
	refused(t, c.db, map[string]string{
		"centre_pkey":                         `INSERT INTO centre (address, certificate, private_key) VALUES ('x', '', '')`,
		"centre_is_one":                       `UPDATE centre SET singleton = false`,
		"sites_sha256":                        `UPDATE sites SET key_hash = 'short'`,
		"sites_have_a_name":                   `UPDATE sites SET name = ' '`,
		"site_alerts_known_status":            `UPDATE site_alerts SET status = 'done'`,
		"site_alerts_known_outcome":           `UPDATE site_alerts SET outcome = 'maybe'`,
		"site_alerts_count_versions":          `UPDATE site_alerts SET version = 0`,
		"watch_entries_added_here_or_there":   `UPDATE watch_entries SET created_by = NULL`,
		"watch_entries_shared_by_their_owner": `UPDATE watch_entries SET created_by = NULL, centre_user = 'olena'`,
		"watch_entries_one_per_revision": `
			INSERT INTO watch_entries (plate, reason, priority, created_by, shared_revision) SELECT 'KA9999KA', reason, priority, created_by, shared_revision FROM watch_entries`,
	})
	refused(t, s.db, map[string]string{
		"uplink_knows_a_record_with_its_hash":    `UPDATE uplink SET list_hash = NULL`,
		"uplink_knows_an_alert_with_its_version": `UPDATE uplink SET confirmed_version = NULL`,
		"watch_entries_removed_by_someone":       `UPDATE watch_entries SET removed_at = now(), removed_by = (SELECT id FROM users LIMIT 1) WHERE centre_user IS NOT NULL`,
	})
}

func TestTheExchangeHasOnlyItsRights(t *testing.T) {
	c, s := newCentre(t), newJoined(t)
	denied := func(err error, what string) {
		t.Helper()
		assert.True(t, err != nil && strings.Contains(err.Error(), "permission denied"), "%s: %v", what, err)
	}
	_, err := c.api.Centre(t.Context())
	denied(err, "the API reads the key of the centre")
	_, err = c.centre.SignInRecord(t.Context(), "olena")
	denied(err, "the centre reads passwords")
	_, err = c.centre.AddSite(t.Context(), "centre", "rogue", sha256.Sum256(nil))
	denied(err, "the centre adds a site")
	_, err = s.api.Uplink(t.Context())
	denied(err, "the API reads the key of the site")
	denied(s.uplink.AllowCentreSearches(t.Context(), "uplink", true), "the uplink allows searches")
	_, err = s.uplink.SignInRecord(t.Context(), "olena")
	denied(err, "the uplink reads passwords")
	_, err = s.uplink.AcknowledgeAlert(t.Context(), s.olena, "", uuid.New())
	denied(err, "the uplink handles alerts")
}
