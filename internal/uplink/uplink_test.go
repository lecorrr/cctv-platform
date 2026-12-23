//go:build integration

package uplink_test

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"math/big"
	"net"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/lecorrr/cctv-platform/internal/access"
	"github.com/lecorrr/cctv-platform/internal/alert"
	"github.com/lecorrr/cctv-platform/internal/audit"
	"github.com/lecorrr/cctv-platform/internal/bus"
	"github.com/lecorrr/cctv-platform/internal/centre"
	"github.com/lecorrr/cctv-platform/internal/clickhouse"
	"github.com/lecorrr/cctv-platform/internal/detection"
	"github.com/lecorrr/cctv-platform/internal/exchange"
	"github.com/lecorrr/cctv-platform/internal/gen/exchangev1"
	"github.com/lecorrr/cctv-platform/internal/licensing"
	"github.com/lecorrr/cctv-platform/internal/link"
	"github.com/lecorrr/cctv-platform/internal/pki"
	"github.com/lecorrr/cctv-platform/internal/postgres"
	"github.com/lecorrr/cctv-platform/internal/sealed"
	"github.com/lecorrr/cctv-platform/internal/testenv"
	"github.com/lecorrr/cctv-platform/internal/uplink"
)

const soon = 15 * time.Second

// installation is one side of the exchange, with its own databases and its own NATS.
type installation struct {
	t       *testing.T
	db      *testenv.Postgres
	owner   *postgres.Store
	api     *postgres.Store
	alerter *postgres.Store
	bus     *nats.Conn
	// Where changes of the watchlist are announced.
	changes   *nats.Conn
	announces bool
	key       *sealed.Key
	camera    uuid.UUID
	olena     postgres.User
}

func install(t *testing.T) *installation {
	t.Helper()
	i := &installation{t: t, db: testenv.StartPostgres(t), announces: true}
	var err error
	i.owner, err = postgres.Open(t.Context(), i.db.OwnerURL(), "test")
	require.NoError(t, err)
	t.Cleanup(i.owner.Close)
	i.api, i.alerter = i.db.Store("cctv_api"), i.db.Store("cctv_alerter")
	i.key, err = sealed.NewKey(strings.Repeat("secret", 8), sealed.Exchange)
	require.NoError(t, err)
	require.NoError(t, i.owner.EnsureInstallation(t.Context(), "setup"))
	cameras, err := i.owner.AddDevice(t.Context(), "setup", "gate server", "key", []postgres.NewCamera{{Name: "gate 1", Group: "Kyiv"}}, 10)
	require.NoError(t, err)
	i.camera = cameras[0]
	require.NoError(t, i.owner.AddUser(t.Context(), "setup", postgres.NewUser{Login: "olena", PasswordHash: "x", Role: access.Supervisor, CameraGroups: []string{"Kyiv"}}))
	record, err := i.api.SignInRecord(t.Context(), "olena")
	require.NoError(t, err)
	i.olena = record.User
	return i
}

func (i *installation) watch(plate string, shared bool) uuid.UUID {
	i.t.Helper()
	entry, err := i.api.AddWatchEntry(i.t.Context(), i.olena, "", postgres.NewWatchEntry{Plate: plate, Reason: "wanted, case 5-2026", Priority: alert.High, Shared: shared})
	require.NoError(i.t, err)
	i.announce()
	return entry.ID
}

func (i *installation) unwatch(id uuid.UUID) {
	i.t.Helper()
	require.NoError(i.t, i.api.RemoveWatchEntry(i.t.Context(), i.olena, "", id))
	i.announce()
}

// announce does what the API does after a change.
func (i *installation) announce() {
	i.t.Helper()
	if !i.announces {
		return
	}
	require.NoError(i.t, i.changes.Publish(bus.WatchlistChanged, nil))
}

// pair is a centre, a site that has joined it, and the line between them.
type pair struct {
	centre, site *installation
	id           uuid.UUID
	// Where alerts at the site are announced.
	siteAlerts *nats.Conn
	// How the API of the centre asks the sites.
	asker     *nats.Conn
	line      *testenv.Cable
	authority *pki.Authority
	stop      map[string]func()
}

// connect starts what the two need and joins them, in the way of an administrator.
func connect(t *testing.T) *pair {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	addr := listener.Addr().String()
	require.NoError(t, listener.Close())
	p := &pair{centre: install(t), site: install(t), line: testenv.NewCable(t, addr), stop: map[string]func(){}}
	centreNATS, siteNATS := startNATS(t), startNATS(t)
	p.centre.bus, _ = centreNATS.Connect("centre")
	p.asker, _ = centreNATS.Connect("api")
	p.site.bus, _ = siteNATS.Connect("uplink")
	p.siteAlerts, _ = siteNATS.Connect("alerter")
	p.centre.changes, p.site.changes = p.asker, p.site.bus

	require.NoError(t, centre.Make(t.Context(), p.centre.owner, p.centre.key, "admin", p.line.Addr()))
	p.id = p.join(t, p.site, "Kyiv")
	made, err := p.centre.owner.Centre(t.Context())
	require.NoError(t, err)
	seed, err := p.centre.key.Open(made.PrivateKey, centre.KeyOwner)
	require.NoError(t, err)
	p.authority, err = pki.OpenAuthority(made.Certificate, []byte(seed))
	require.NoError(t, err)

	c := &centre.Centre{Store: p.centre.db.Store("cctv_centre"), Key: p.centre.key, Bus: p.centre.bus, Announce: func() {}, Addr: addr, Log: testenv.Logger(t)}
	p.run(t, "centre", c.Run)
	events, err := clickhouse.Open(testenv.StartClickHouse(t))
	require.NoError(t, err)
	t.Cleanup(func() { _ = events.Close() })
	require.NoError(t, events.Insert(t.Context(), []detection.Detection{{
		ID: uuid.New(), CameraID: p.site.camera, DeviceID: uuid.New(), SeenAt: time.Now().Add(-time.Hour).Truncate(time.Millisecond).UTC(), ReceivedAt: time.Now().UTC(),
		Plate: &detection.PlateRead{Text: "AA1234BB", Confidence: 0.9}, VehicleClass: "car", Colour: "red",
	}}))
	p.startUplink(t, events)
	return p
}

func startNATS(t *testing.T) *testenv.NATS {
	server := testenv.StartNATS(t)
	server.Setup()
	return server
}

func (p *pair) startUplink(t *testing.T, events *clickhouse.Store) {
	t.Helper()
	store := p.site.db.Store("cctv_uplink")
	u := &uplink.Uplink{
		Store: store, Events: events, Licence: licensing.NewKeeper(store, nil, testenv.Logger(t)), Key: p.site.key, Bus: p.site.bus,
		Interval: time.Second, Version: "test", Log: testenv.Logger(t),
	}
	p.run(t, "uplink", u.Run)
}

func (p *pair) run(t *testing.T, name string, part func(context.Context) error) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- part(ctx) }()
	p.stop[name] = sync.OnceFunc(func() {
		cancel()
		select {
		case err := <-done:
			assert.NoError(t, err, name) //nolint:testifylint // the other parts have to stop too
		case <-time.After(soon):
			t.Errorf("%s does not stop", name)
		}
	})
	t.Cleanup(p.stop[name])
}

// join returns the id that the centre gave to the site.
func (p *pair) join(t *testing.T, site *installation, name string) uuid.UUID {
	t.Helper()
	der, err := uplink.Request(t.Context(), site.owner, site.key)
	require.NoError(t, err)
	request, err := pki.ParseRequest(der)
	require.NoError(t, err)
	answer, err := centre.AddSite(t.Context(), p.centre.owner, p.centre.key, "admin", name, request)
	require.NoError(t, err)
	data, err := json.Marshal(answer)
	require.NoError(t, err)
	var carried exchange.Invitation
	require.NoError(t, json.Unmarshal(data, &carried))
	require.NoError(t, uplink.Join(t.Context(), site.owner, site.key, "admin", carried))
	return answer.SiteID
}

// plates are those that the site looks for.
func (p *pair) plates() []string {
	entries, err := p.site.api.WatchedPlates(context.Background())
	require.NoError(p.site.t, err)
	var plates []string
	for _, e := range entries {
		plates = append(plates, e.Plate)
	}
	return slices.Sorted(slices.Values(plates))
}

func (p *pair) waitForPlates(want ...string) {
	p.site.t.Helper()
	require.EventuallyWithT(p.site.t, func(c *assert.CollectT) { assert.Equal(c, want, p.plates()) }, soon, 20*time.Millisecond)
}

func (p *pair) see(entry uuid.UUID, at time.Time) {
	p.site.t.Helper()
	changed, err := p.site.alerter.RecordSighting(p.site.t.Context(), alert.Sighting{DetectionID: uuid.New(), WatchEntryID: entry, CameraID: p.site.camera, PlateRead: "AA1234BB", SeenAt: at})
	require.NoError(p.site.t, err)
	require.True(p.site.t, changed)
}

func (p *pair) reported() []postgres.SiteAlert {
	alerts, err := p.centre.api.SiteAlerts(context.Background(), p.centre.olena.ID, postgres.SiteAlertFilter{Limit: 200})
	require.NoError(p.centre.t, err)
	return alerts
}

func (p *pair) status() postgres.Site {
	sites, err := p.centre.api.VisibleSites(context.Background(), p.centre.olena.ID)
	require.NoError(p.centre.t, err)
	require.Len(p.centre.t, sites, 1)
	return sites[0]
}

var noon = time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

func TestAPlateGoesOutAndItsAlertComesBack(t *testing.T) {
	p := connect(t)
	require.EventuallyWithT(t, func(c *assert.CollectT) {
		s := p.status()
		assert.True(c, s.Online(time.Now()))
		if assert.NotNil(c, s.AuditConfirmedAt) {
			assert.Equal(c, "test", *s.Version)
			assert.Equal(c, "trial", *s.Licence)
			assert.Equal(c, 1, *s.Cameras)
			assert.Less(c, s.ClockAhead.Abs(), time.Second)
			assert.WithinDuration(c, time.Now().Add(pki.SiteLife), *s.CertificateUntil, time.Hour)
		}
	}, soon, 20*time.Millisecond)

	p.centre.watch("KA0001AA", false)
	wanted := p.centre.watch("AA1234BB", true)
	p.waitForPlates("AA1234BB")
	p.see(wanted, noon)
	require.Eventually(t, func() bool { return len(p.reported()) == 1 }, soon, 20*time.Millisecond)
	assert.Equal(t, "Kyiv", p.reported()[0].SiteName)
	assert.Equal(t, "gate 1", p.reported()[0].CameraName)
	_, err := p.site.api.CloseAlert(t.Context(), p.site.olena, "", p.reported()[0].ID, "confirmed", "handed over")
	require.NoError(t, err)
	require.Eventually(t, func() bool { return p.reported()[0].Status == alert.Closed }, soon, 20*time.Millisecond)
	p.centre.unwatch(wanted)
	p.waitForPlates()

	link, err := p.site.owner.Uplink(t.Context())
	require.NoError(t, err)
	assert.Empty(t, link.Problem)
	assert.WithinDuration(t, time.Now(), *link.ContactedAt, soon)
}

// Alerts that are no business of the centre come faster than the site calls on its own.
func TestABusySiteStillCalls(t *testing.T) {
	p := connect(t)
	require.Eventually(t, func() bool { return p.status().SeenAt != nil }, soon, 20*time.Millisecond)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() {
		for ctx.Err() == nil {
			_ = p.siteAlerts.Publish("alerts.v1."+p.site.camera.String(), nil)
			time.Sleep(100 * time.Millisecond)
		}
	}()
	time.Sleep(time.Second)
	p.centre.announces = false // the hint got lost
	p.centre.watch("AA1234BB", true)
	p.waitForPlates("AA1234BB")
	before := *p.status().SeenAt
	require.Eventually(t, func() bool { return p.status().SeenAt.After(before) }, soon, 20*time.Millisecond)

	p.line.Cut()
	outOfTouch := func() bool {
		link, err := p.site.owner.Uplink(t.Context())
		return err == nil && link.Problem != ""
	}
	require.Eventually(t, outOfTouch, soon, 20*time.Millisecond)
	require.Never(t, func() bool { return !outOfTouch() }, 2*time.Second, 20*time.Millisecond, "having nothing to report is not being in touch")
}

func TestWhatHappensWhileTheLineIsDown(t *testing.T) {
	p := connect(t)
	first, second := p.centre.watch("AA1234BB", true), p.centre.watch("AA0002AA", true)
	p.waitForPlates("AA0002AA", "AA1234BB")

	p.line.Cut()
	p.centre.unwatch(second)
	p.centre.watch("AA0003AA", true)
	const visits = 130 // more than one report carries
	for i := range visits {
		p.see(first, noon.Add(time.Duration(i)*time.Hour))
		p.see(first, noon.Add(time.Duration(i)*time.Hour+time.Minute))
	}
	require.EventuallyWithT(t, func(c *assert.CollectT) {
		link, err := p.site.owner.Uplink(context.Background())
		require.NoError(c, err)
		assert.NotEmpty(c, link.Problem, "the administrator can see it")
	}, soon, 50*time.Millisecond)
	assert.Empty(t, p.reported())
	assert.Equal(t, []string{"AA0002AA", "AA1234BB"}, p.plates(), "it goes on with what it knows")

	p.line.Mend()
	require.Eventually(t, func() bool { return len(p.reported()) == visits }, soon, 50*time.Millisecond)
	for _, a := range p.reported() {
		assert.Equal(t, 2, a.Version)
		assert.Equal(t, 2, a.Sightings)
	}
	p.waitForPlates("AA0003AA", "AA1234BB")
	require.EventuallyWithT(t, func(c *assert.CollectT) { assert.Zero(c, *p.status().AlertsWaiting) }, soon, 50*time.Millisecond)
}

func TestARestoredCentreGetsEverythingAgain(t *testing.T) {
	p := connect(t)
	kept := p.centre.watch("AA1234BB", true)
	backup, err := p.centre.owner.AuditHead(t.Context())
	require.NoError(t, err)
	p.centre.watch("AA0002AA", true)
	p.waitForPlates("AA0002AA", "AA1234BB")
	p.see(kept, noon)
	p.see(kept, noon.Add(time.Hour))
	require.Eventually(t, func() bool { return len(p.reported()) == 2 }, soon, 20*time.Millisecond)
	require.Eventually(t, func() bool { return p.waiting() == 0 }, soon, 20*time.Millisecond)

	p.line.Cut()
	require.NoError(t, p.centre.db.Exec(`ALTER TABLE audit_records DISABLE TRIGGER audit_records_only_grow`))
	require.NoError(t, p.centre.db.Exec(`DELETE FROM site_alerts`))
	require.NoError(t, p.centre.db.Exec(`DELETE FROM watch_entries WHERE shared_revision > $1`, backup.Seq))
	require.NoError(t, p.centre.db.Exec(`DELETE FROM audit_records WHERE seq > $1`, backup.Seq))
	p.centre.watch("AA0003AA", true)
	p.line.Mend()
	require.Eventually(t, func() bool { return len(p.reported()) == 2 }, soon, 50*time.Millisecond, "although nothing has happened at the site since")
	p.waitForPlates("AA0003AA", "AA1234BB")
}

func (p *pair) waiting() int {
	count, err := p.site.owner.CountAlertsForCentre(context.Background())
	require.NoError(p.site.t, err)
	return count
}

func TestARewrittenLogShowsAtTheCentre(t *testing.T) {
	p := connect(t)
	require.Eventually(t, func() bool { return p.status().AuditConfirmedAt != nil }, soon, 20*time.Millisecond)
	assert.Empty(t, *p.status().AuditProblem)
	// Whoever owns the site's database can rewrite the whole chain so that it is valid again.
	require.NoError(t, p.site.db.Exec(`ALTER TABLE audit_records DISABLE TRIGGER audit_records_only_grow`))
	require.NoError(t, p.site.db.Exec(`UPDATE audit_records SET hash = sha256(hash)`))
	require.Eventually(t, func() bool { return *p.status().AuditProblem != "" }, soon, 20*time.Millisecond)
	require.NoError(t, p.centre.owner.AcceptSiteLog(t.Context(), "admin", "Kyiv"))
	require.Eventually(t, func() bool { return *p.status().AuditProblem == "" && p.status().AuditConfirmedAt != nil }, soon, 20*time.Millisecond)
}

func TestARemovedSite(t *testing.T) {
	p := connect(t)
	wanted := p.centre.watch("AA1234BB", true)
	p.waitForPlates("AA1234BB")
	require.NoError(t, p.centre.owner.RemoveSite(t.Context(), "admin", "Kyiv"))
	require.EventuallyWithT(t, func(c *assert.CollectT) {
		link, err := p.site.owner.Uplink(context.Background())
		require.NoError(c, err)
		assert.Contains(c, strings.ToLower(link.Problem), "authorization")
	}, soon, 50*time.Millisecond)
	p.see(wanted, noon)
	time.Sleep(3 * time.Second)
	assert.Empty(t, p.reported(), "it is not let in again")

	// It can come back as a new site.
	require.NoError(t, p.site.owner.LeaveCentre(t.Context(), "admin"))
	assert.Empty(t, p.plates())
	p.join(t, p.site, "Kyiv")
	p.waitForPlates("AA1234BB")
	p.see(wanted, noon.Add(time.Hour))
	require.Eventually(t, func() bool { return len(p.reported()) == 1 }, soon, 20*time.Millisecond)
}

func TestTheCentreSearchesASite(t *testing.T) {
	p := connect(t)
	require.Eventually(t, func() bool { return p.status().SeenAt != nil }, soon, 20*time.Millisecond)
	search := func(change func(*exchangev1.SearchRequest)) ([]*exchangev1.SiteDetection, error) {
		question, answer := &exchangev1.SearchRequest{
			AskedBy: "olena", Reason: "wanted, case 5-2026", From: timestamppb.New(time.Now().Add(-24 * time.Hour)), To: timestamppb.Now(), Limit: 10,
			Plate: &exchangev1.PlateQuery{Text: "аа 1234 вв", Match: "exact"},
		}, &exchangev1.SearchResponse{}
		change(question)
		err := link.AskSite(t.Context(), p.asker, p.id, question, answer)
		return answer.GetDetections(), err
	}
	as := func(*exchangev1.SearchRequest) {}

	found, err := search(as)
	require.NoError(t, err)
	require.Len(t, found, 1)
	assert.Equal(t, "gate 1", found[0].GetCameraName())
	assert.Equal(t, "AA1234BB", found[0].GetPlate().GetText())
	assert.Equal(t, "red", found[0].GetColour())
	found, err = search(func(q *exchangev1.SearchRequest) { q.Plate.Text, q.Plate.Match = "KA*", "pattern" })
	require.NoError(t, err)
	assert.Empty(t, found)
	searches, err := p.site.owner.AuditRecords(t.Context(), postgres.AuditFilter{Actor: "centre:olena", Limit: 10})
	require.NoError(t, err)
	require.Len(t, searches, 2)
	assert.Equal(t, audit.DetectionSearch, searches[1].Action)
	assert.Equal(t, "wanted, case 5-2026", searches[1].Reason)
	assert.Contains(t, string(searches[1].Details), "аа 1234 вв")

	// The rules of the site hold, whatever the centre has let through.
	for name, change := range map[string]func(*exchangev1.SearchRequest){
		"nobody asks":        func(q *exchangev1.SearchRequest) { q.AskedBy = "" },
		"no reason":          func(q *exchangev1.SearchRequest) { q.Reason = "          x" },
		"no time":            func(q *exchangev1.SearchRequest) { q.From = nil },
		"the wrong way":      func(q *exchangev1.SearchRequest) { q.From, q.To = q.GetTo(), q.GetFrom() },
		"half a year":        func(q *exchangev1.SearchRequest) { q.From = timestamppb.New(time.Now().AddDate(0, -6, 0)) },
		"too many":           func(q *exchangev1.SearchRequest) { q.Limit = 5000 },
		"none":               func(q *exchangev1.SearchRequest) { q.Limit = 0 },
		"every plate":        func(q *exchangev1.SearchRequest) { q.Plate.Text, q.Plate.Match = "*", "pattern" },
		"another match":      func(q *exchangev1.SearchRequest) { q.Plate.Match = "regexp" },
		"too much alike":     func(q *exchangev1.SearchRequest) { q.Plate.Match, q.Plate.MaxDistance = "similar", 9 },
		"a plate of nothing": func(q *exchangev1.SearchRequest) { q.Plate.Text = "" },
	} {
		_, err := search(change)
		require.ErrorIs(t, err, link.ErrRefused, name)
	}
	searches, err = p.site.owner.AuditRecords(t.Context(), postgres.AuditFilter{Action: string(audit.DetectionSearch), Limit: 100})
	require.NoError(t, err)
	assert.Len(t, searches, 2, "what does not run is not written down as a search")

	require.NoError(t, p.site.owner.AllowCentreSearches(t.Context(), "admin", false))
	_, err = search(as)
	require.ErrorIs(t, err, link.ErrRefused)
	require.ErrorContains(t, err, "does not let its centre search")
	require.NoError(t, p.site.owner.AllowCentreSearches(t.Context(), "admin", true))

	// Without an audit record nothing is looked for.
	require.NoError(t, p.site.db.Exec(`REVOKE INSERT ON audit_records FROM cctv_uplink`))
	found, err = search(as)
	require.ErrorIs(t, err, link.ErrAway)
	assert.Empty(t, found)
	assert.NotContains(t, err.Error(), "permission", "the reason is for the log of the site")
	require.NoError(t, p.site.db.Exec(`GRANT INSERT ON audit_records TO cctv_uplink`))

	p.line.Cut()
	began := time.Now()
	_, err = search(as)
	require.ErrorIs(t, err, link.ErrAway)
	assert.Less(t, time.Since(began), 2*link.SearchTimeout)
}

func TestStrangersAndNeighbours(t *testing.T) {
	p := connect(t)
	require.Eventually(t, func() bool { return p.status().SeenAt != nil }, soon, 20*time.Millisecond)
	_, err := nats.Connect("nats://"+p.line.Addr(), nats.Timeout(2*time.Second))
	require.Error(t, err, "without TLS")
	pool := x509.NewCertPool()
	ca, err := x509.ParseCertificate(p.authority.Certificate())
	require.NoError(t, err)
	pool.AddCert(ca)
	_, err = nats.Connect("tls://"+p.line.Addr(), nats.TLSHandshakeFirst(), nats.Secure(&tls.Config{RootCAs: pool, ServerName: "127.0.0.1", MinVersion: tls.VersionTLS13}))
	require.Error(t, err, "without a certificate")

	// A certificate that is good, of a key that no site has.
	key, unknown := p.certificate(t, nil, time.Now().Add(-time.Hour), time.Now().Add(time.Hour))
	_, err = p.dial(t, key, unknown)
	require.ErrorIs(t, err, nats.ErrAuthorization)

	// Lviv is a site like any other. It must neither hear nor say anything for Kyiv.
	lviv := install(t)
	lvivID := p.join(t, lviv, "Lviv")
	joined, err := lviv.owner.Uplink(t.Context())
	require.NoError(t, err)
	opened, err := lviv.key.Open(joined.PrivateKey, uplink.KeyOwner)
	require.NoError(t, err)
	nc, err := p.dial(t, ed25519.PrivateKey(opened), joined.Certificate, nats.CustomInboxPrefix(link.InboxPrefix(lvivID)), nats.PermissionErrOnSubscribe(true))
	require.NoError(t, err)
	defer nc.Close()
	ask := func(site uuid.UUID, what string) error {
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		return link.Ask(ctx, nc, link.SubjectOf(site, what), &exchangev1.GetWatchlistRequest{}, &exchangev1.GetWatchlistResponse{})
	}
	require.NoError(t, ask(lvivID, link.Watchlist))
	require.ErrorIs(t, ask(p.id, link.Watchlist), link.ErrAway)
	require.ErrorContains(t, nc.LastError(), "permissions violation")
	require.ErrorIs(t, ask(p.id, link.Search), link.ErrAway)
	for _, subject := range []string{">", "sites.v1.>", link.InboxPrefix(p.id) + ".>", link.SubjectOf(p.id, link.Search), link.SubjectOf(lvivID, link.Alerts)} {
		sub, err := nc.SubscribeSync(subject)
		require.NoError(t, err)
		require.NoError(t, nc.Flush())
		_, err = sub.NextMsg(1500 * time.Millisecond) // Kyiv calls every second
		require.ErrorContains(t, err, "permissions violation", subject)
	}
}

func (p *pair) dial(t *testing.T, key ed25519.PrivateKey, certificate []byte, options ...nats.Option) (*nats.Conn, error) {
	t.Helper()
	config, _, err := pki.SiteConfig(key, certificate, p.authority.Certificate(), "127.0.0.1")
	require.NoError(t, err)
	return nats.Connect("tls://"+p.line.Addr(), append(options, nats.Secure(config), nats.TLSHandshakeFirst(), nats.NoReconnect())...)
}

// certificate is one that the authority signed for any time, for a key or a new one.
func (p *pair) certificate(t *testing.T, key ed25519.PrivateKey, from, to time.Time) (ed25519.PrivateKey, []byte) {
	t.Helper()
	var err error
	if key == nil {
		key, err = pki.NewSiteKey()
		require.NoError(t, err)
	}
	ca, err := x509.ParseCertificate(p.authority.Certificate())
	require.NoError(t, err)
	der, err := x509.CreateCertificate(rand.Reader, &x509.Certificate{
		SerialNumber: big.NewInt(7), Subject: pkix.Name{CommonName: "Kyiv"}, NotBefore: from, NotAfter: to,
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}, ca, key.Public(), ed25519.NewKeyFromSeed(p.authority.Key()))
	require.NoError(t, err)
	return key, der
}

func TestACertificateIsRenewedInTime(t *testing.T) {
	p := connect(t)
	require.Eventually(t, func() bool { return p.status().SeenAt != nil }, soon, 20*time.Millisecond)
	now, err := p.site.owner.Uplink(t.Context())
	require.NoError(t, err)
	opened, err := p.site.key.Open(now.PrivateKey, uplink.KeyOwner)
	require.NoError(t, err)
	_, old := p.certificate(t, ed25519.PrivateKey(opened), time.Now().AddDate(0, 0, -300), time.Now().AddDate(0, 0, 60))
	require.NoError(t, p.site.owner.RenewCertificate(t.Context(), p.id, old))
	renewed := now
	require.Eventually(t, func() bool {
		renewed, err = p.site.owner.Uplink(t.Context())
		return err == nil && !bytes.Equal(renewed.Certificate, old)
	}, soon, 50*time.Millisecond)
	assert.False(t, bytes.Equal(renewed.Certificate, now.Certificate), "it is another one than the first")
	assert.Equal(t, now.PrivateKey, renewed.PrivateKey)
	certificate, err := x509.ParseCertificate(renewed.Certificate)
	require.NoError(t, err)
	assert.Equal(t, "Kyiv", certificate.Subject.CommonName)
	require.Eventually(t, func() bool { return p.status().CertificateUntil.Equal(certificate.NotAfter) }, soon, 50*time.Millisecond, "and it is in use")

	// Nobody gets a certificate for a key that is not theirs.
	nc, err := p.dial(t, ed25519.PrivateKey(opened), renewed.Certificate, nats.CustomInboxPrefix(link.InboxPrefix(p.id)))
	require.NoError(t, err)
	defer nc.Close()
	another, err := pki.NewSiteKey()
	require.NoError(t, err)
	request, err := pki.NewRequest(another)
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(t.Context(), soon)
	defer cancel()
	err = link.Ask(ctx, nc, link.SubjectOf(p.id, link.Certificate), &exchangev1.RenewCertificateRequest{CertificateRequest: request}, &exchangev1.RenewCertificateResponse{})
	require.ErrorIs(t, err, link.ErrRefused)
	require.ErrorContains(t, err, "another key")
}

func TestAConnectionEndsWithItsCertificate(t *testing.T) {
	p := connect(t)
	now, err := p.site.owner.Uplink(t.Context())
	require.NoError(t, err)
	opened, err := p.site.key.Open(now.PrivateKey, uplink.KeyOwner)
	require.NoError(t, err)
	key, short := p.certificate(t, ed25519.PrivateKey(opened), time.Now().Add(-time.Hour), time.Now().Add(3*time.Second))
	nc, err := p.dial(t, key, short)
	require.NoError(t, err)
	defer nc.Close()
	require.Eventually(t, nc.IsClosed, soon, 20*time.Millisecond)
	_, err = p.dial(t, key, short)
	require.Error(t, err)
}

func TestAnAnswerForAnotherRequest(t *testing.T) {
	p := connect(t)
	odesa := install(t)
	first, err := uplink.Request(t.Context(), odesa.owner, odesa.key)
	require.NoError(t, err)
	request, err := pki.ParseRequest(first)
	require.NoError(t, err)
	answer, err := centre.AddSite(t.Context(), p.centre.owner, p.centre.key, "admin", "Odesa", request)
	require.NoError(t, err)
	_, err = uplink.Request(t.Context(), odesa.owner, odesa.key) // somebody asked again
	require.NoError(t, err)
	require.ErrorContains(t, uplink.Join(t.Context(), odesa.owner, odesa.key, "admin", answer), "another key")
	answer.Centre = "no port"
	require.ErrorContains(t, uplink.Join(t.Context(), odesa.owner, odesa.key, "admin", answer), "HOST:PORT")
	_, err = centre.AddSite(t.Context(), p.centre.owner, p.centre.key, "admin", "Odesa 2", request)
	require.ErrorIs(t, err, postgres.ErrConflict, "one key is one site")
	require.ErrorContains(t, centre.Make(t.Context(), odesa.owner, odesa.key, "admin", "centre"), "HOST:PORT")
	_, err = centre.AddSite(t.Context(), odesa.owner, odesa.key, "admin", "x", request)
	require.ErrorIs(t, err, postgres.ErrNotFound, "it is not a centre")
}

func TestTheAdministratorSeesWhatIsWrong(t *testing.T) {
	p := connect(t)
	require.Eventually(t, func() bool { return p.status().SeenAt != nil }, soon, 20*time.Millisecond)
	problem := func(want string) {
		t.Helper()
		require.EventuallyWithT(t, func(c *assert.CollectT) {
			link, err := p.site.owner.Uplink(context.Background())
			require.NoError(c, err)
			assert.Contains(c, link.Problem, want)
		}, soon, 50*time.Millisecond)
	}
	p.line.Cut()
	problem("EOF")
	p.line.Mend()
	require.EventuallyWithT(t, func(c *assert.CollectT) {
		link, err := p.site.owner.Uplink(context.Background())
		require.NoError(c, err)
		assert.Empty(c, link.Problem)
	}, soon, 50*time.Millisecond)

	p.stop["uplink"]()
	var err error
	p.site.key, err = sealed.NewKey(strings.Repeat("another secret", 4), sealed.Exchange) // somebody made a new .env
	require.NoError(t, err)
	p.startUplink(t, nil)
	problem("open the key of this site")
}
