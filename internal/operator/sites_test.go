//go:build integration

package operator_test

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"

	"github.com/lecorrr/cctv-platform/internal/alert"
	"github.com/lecorrr/cctv-platform/internal/audit"
	"github.com/lecorrr/cctv-platform/internal/detection"
	"github.com/lecorrr/cctv-platform/internal/exchange"
	"github.com/lecorrr/cctv-platform/internal/gen/exchangev1"
	"github.com/lecorrr/cctv-platform/internal/licence"
	"github.com/lecorrr/cctv-platform/internal/link"
	"github.com/lecorrr/cctv-platform/internal/postgres"
	"github.com/lecorrr/cctv-platform/internal/search"
	"github.com/lecorrr/cctv-platform/internal/testenv"
)

// asCentre gives the installation two sites. Their names are those of the camera groups, so everybody but petro sees
// north and petro sees south.
func (i *installation) asCentre() (north, south uuid.UUID) {
	i.t.Helper()
	require.NoError(i.t, i.owner.MakeCentre(i.t.Context(), "admin", postgres.Centre{Address: "centre:8483", Certificate: []byte("x"), PrivateKey: []byte("x")}))
	return i.addSite("north"), i.addSite("south")
}

func (i *installation) addSite(name string) uuid.UUID {
	i.t.Helper()
	id, err := i.owner.AddSite(i.t.Context(), "admin", name, sha256.Sum256([]byte(name)))
	require.NoError(i.t, err)
	return id
}

func (i *installation) shared(token, plate string) uuid.UUID {
	i.t.Helper()
	status, entry := i.call(token, "POST", "/v1/watch-entries", object{"plate": plate, "reason": "wanted, case 5-2026", "priority": "high", "scope": "shared"})
	require.Equal(i.t, http.StatusCreated, status, entry)
	assert.Equal(i.t, "shared", entry["scope"])
	return uuid.MustParse(entry["id"].(string))
}

func (i *installation) report(site uuid.UUID, a exchange.Alert) {
	i.t.Helper()
	refused, err := i.db.Store("cctv_centre").StoreSiteAlerts(i.t.Context(), site, []exchange.Alert{a}, nil)
	require.NoError(i.t, err)
	require.Empty(i.t, refused)
	i.deps.Announce()
}

func siteAlert(entry uuid.UUID) exchange.Alert {
	id, err := uuid.NewV7()
	if err != nil {
		panic(err)
	}
	now := time.Now().UTC().Truncate(time.Millisecond)
	return exchange.Alert{ID: id, Version: 1, WatchEntryID: entry, CameraID: uuid.New(), CameraName: "gate 1", PlateRead: "AA1234BB",
		Status: alert.New, Sightings: 1, FirstSeenAt: now, LastSeenAt: now}
}

func TestWhoAddsAndRemovesSharedPlates(t *testing.T) {
	i := install(t)
	supervisor := i.signIn("supervisor")
	body := object{"plate": "AA1234BB", "reason": "wanted, case 5-2026", "priority": "high", "scope": "shared"}
	status, answer := i.call(supervisor, "POST", "/v1/watch-entries", body)
	assert.Equal(t, http.StatusConflict, status)
	assert.Contains(t, answer["detail"], "not a centre")
	i.asCentre()
	i.shared(supervisor, "AA1234BB")
	delete(body, "scope")
	body["plate"] = "KA0001AA"
	_, answer = i.call(supervisor, "POST", "/v1/watch-entries", body)
	assert.Equal(t, "local", answer["scope"])

	// At a site.
	require.NoError(t, i.owner.JoinCentre(t.Context(), "admin", postgres.Uplink{SiteID: uuid.New(), SiteName: "x", Address: "x:1", Authority: []byte("x"), Certificate: []byte("x"), PrivateKey: []byte("x")}))
	theirs := exchange.Entry{ID: uuid.New(), Watched: &exchange.Watched{Plate: "AA1234BB", Reason: "wanted, case 6-2026", Priority: alert.High, AddedBy: "halyna", AddedAt: time.Now()}}
	_, err := i.owner.ReceiveWatchlist(t.Context(), []exchange.Entry{theirs}, true, audit.Head{Seq: 1, Hash: []byte("x")})
	require.NoError(t, err)
	_, answer = i.call(supervisor, "GET", "/v1/watch-entries?active=true", nil)
	scopes := map[any]any{}
	for _, e := range items(answer) {
		scopes[e["id"]] = []any{e["scope"], e["created_by"]}
	}
	assert.Equal(t, []any{"centre", "halyna"}, scopes[theirs.ID.String()])
	assert.Len(t, scopes, 3)
	status, answer = i.call(supervisor, "DELETE", "/v1/watch-entries/"+theirs.ID.String(), nil)
	assert.Equal(t, http.StatusConflict, status)
	assert.Contains(t, answer["detail"], "comes from the centre")
}

func TestSitesAndTheirAlerts(t *testing.T) {
	i := install(t)
	supervisor, petro := i.signIn("supervisor"), i.signIn("petro")
	_, answer := i.call(supervisor, "GET", "/v1/sites", nil)
	assert.Empty(t, items(answer), "it is not a centre")
	north, south := i.asCentre()
	_, answer = i.call(supervisor, "GET", "/v1/sites", nil)
	assert.Equal(t, []object{{"id": north.String(), "name": "north", "online": false}}, items(answer), "it has never called")

	centre := i.db.Store("cctv_centre")
	status := exchange.Status{SentAt: time.Now().Add(-2 * time.Minute), Version: "v0.4.0", Cameras: 12, CamerasRecorded: 4, CamerasOffline: 1, Licence: "valid", AlertsWaiting: 3,
		CertificateUntil: time.Now().AddDate(1, 0, 0), AuditNewest: audit.Head{Seq: 5, Hash: []byte("x")}}
	_, err := centre.StoreSiteStatus(t.Context(), north, time.Now(), status)
	require.NoError(t, err)
	_, answer = i.call(supervisor, "GET", "/v1/sites", nil)
	require.Len(t, items(answer), 1)
	site := items(answer)[0]
	assert.Equal(t, true, site["online"])
	report := site["report"].(object)
	assert.Equal(t, object{"total": 12.0, "recorded": 4.0, "offline": 1.0}, report["cameras"])
	assert.InDelta(t, -120, report["clock_ahead_seconds"], 1)
	assert.NotContains(t, report["audit_log"], "problem")
	status.AuditNewest.Seq = 4
	_, err = centre.StoreSiteStatus(t.Context(), north, time.Now(), status)
	require.NoError(t, err)
	_, answer = i.call(supervisor, "GET", "/v1/sites", nil)
	assert.Contains(t, items(answer)[0]["report"].(object)["audit_log"].(object)["problem"], "ends with record 4")

	events, _ := i.follow(supervisor, "")
	entry := i.shared(supervisor, "AA1234BB")
	foreign, first, second := siteAlert(entry), siteAlert(entry), siteAlert(entry)
	i.report(south, foreign)
	i.report(north, first)
	var event string
	select {
	case event = <-events:
	case <-time.After(5 * time.Second):
		t.Fatal("no event came")
	}
	assert.Contains(t, event, "event: site-alert\n")
	_, data, _ := strings.Cut(event, "data: ")
	var a object
	require.NoError(t, json.Unmarshal([]byte(data), &a))
	assert.Equal(t, first.ID.String(), a["id"], "the first thing the supervisor hears of is his own site")
	assert.Equal(t, object{"id": north.String(), "name": "north"}, a["site"])
	assert.Equal(t, "AA1234BB", a["plate_watched"])
	assert.Equal(t, "wanted, case 5-2026", a["reason"])
	assert.Equal(t, "gate 1", a["camera"].(object)["name"])

	second.Status, second.HandledBy, second.HandledAt, second.Outcome, second.Note = alert.Closed, new("ivan"), new(time.Now()), new(alert.Outcome("confirmed")), "handed over"
	i.report(north, second)
	_, answer = i.call(supervisor, "GET", "/v1/site-alerts?limit=1", nil)
	require.Len(t, items(answer), 1)
	assert.Equal(t, second.ID.String(), items(answer)[0]["id"])
	assert.Equal(t, "ivan", items(answer)[0]["handled_by"])
	assert.Equal(t, "handed over", items(answer)[0]["note"])
	_, answer = i.call(supervisor, "GET", "/v1/site-alerts?limit=1&cursor="+answer["next_cursor"].(string), nil)
	require.Len(t, items(answer), 1)
	assert.Equal(t, first.ID.String(), items(answer)[0]["id"])
	_, answer = i.call(supervisor, "GET", "/v1/site-alerts?status=closed", nil)
	assert.Len(t, items(answer), 1)
	_, answer = i.call(supervisor, "GET", "/v1/site-alerts?site_id="+south.String(), nil)
	assert.Empty(t, items(answer))
	_, answer = i.call(petro, "GET", "/v1/site-alerts", nil)
	require.Len(t, items(answer), 1)
	assert.Equal(t, foreign.ID.String(), items(answer)[0]["id"])
}

func TestSearchingTheSites(t *testing.T) {
	i := install(t)
	supervisor, petro := i.signIn("supervisor"), i.signIn("petro")
	north, south := i.asCentre()
	var others []uuid.UUID
	for _, name := range []string{"refusing", "silent", "strange"} {
		others = append(others, i.addSite(name))
	}
	require.NoError(t, i.db.Exec(`INSERT INTO user_camera_groups SELECT u.id, g.id FROM users u, camera_groups g WHERE u.login = 'supervisor' AND g.name IN ('refusing', 'silent', 'strange')`))

	// A server for the sites, and what they answer.
	standIn, err := server.NewServer(&server.Options{Host: "127.0.0.1", Port: server.RANDOM_PORT, NoLog: true, NoSigs: true})
	require.NoError(t, err)
	standIn.Start()
	t.Cleanup(standIn.Shutdown)
	require.True(t, standIn.ReadyForConnections(10*time.Second))
	sites, err := nats.Connect(standIn.ClientURL())
	require.NoError(t, err)
	t.Cleanup(sites.Close)
	inside, _ := i.nats.Connect("centre")
	require.NoError(t, link.Forward(t.Context(), inside, sites, testenv.Logger(t)))
	asked := make(chan *exchangev1.SearchRequest, 10)
	found := search.Result{ID: uuid.New(), CameraID: uuid.New(), SeenAt: time.Now().UTC().Truncate(time.Millisecond),
		Plate: &detection.PlateRead{Text: "AA1234BB", Confidence: 0.9}, VehicleClass: "car", Colour: "red", PlateDistance: new(1)}
	answers := map[uuid.UUID]func() (proto.Message, error){
		north: func() (proto.Message, error) {
			return &exchangev1.SearchResponse{Detections: []*exchangev1.SiteDetection{exchange.ResultToProto(found, "gate 1")}}, nil
		},
		others[0]: func() (proto.Message, error) {
			return nil, link.Refuse(errors.New("this site does not let its centre search"))
		},
		others[2]: func() (proto.Message, error) {
			return &exchangev1.SearchResponse{Detections: []*exchangev1.SiteDetection{{Id: "17"}}}, nil
		},
	}
	for id, answer := range answers {
		require.NoError(t, link.AnswerCentre(t.Context(), sites, id, link.Search, testenv.Logger(t),
			func(_ context.Context, _ uuid.UUID, q *exchangev1.SearchRequest) (proto.Message, error) {
				asked <- q
				return answer()
			}))
	}
	require.NoError(t, inside.Flush())

	body := func(changes object) object {
		b := lastDay(object{"plate": object{"text": "аа 1234 ВС", "match": "similar"}})
		maps.Copy(b, changes)
		return b
	}
	began := time.Now()
	status, answer := i.call(supervisor, "POST", "/v1/searches/sites", body(nil))
	require.Equal(t, http.StatusOK, status, answer)
	assert.Less(t, time.Since(began), 5*time.Second, "nobody waits for a site that is not connected")
	results := map[any]object{}
	for _, r := range items(answer) {
		results[r["site"].(object)["name"]] = r
	}
	require.Len(t, results, 4, "and not the site that the supervisor does not see")
	assert.Equal(t, "answered", results["north"]["state"])
	detections := results["north"]["detections"].([]any)
	require.Len(t, detections, 1)
	d := detections[0].(object)
	assert.Equal(t, "gate 1", d["camera"].(object)["name"])
	assert.Equal(t, "AA1234BB", d["plate"].(object)["text"])
	assert.EqualValues(t, 1, d["plate"].(object)["distance"])
	assert.Equal(t, "refused", results["refusing"]["state"])
	assert.Equal(t, "this site does not let its centre search", results["refusing"]["problem"])
	assert.Equal(t, "silent", results["silent"]["state"])
	assert.Equal(t, "silent", results["strange"]["state"])
	assert.Empty(t, results["strange"]["detections"])
	q := <-asked
	assert.Equal(t, "supervisor", q.GetAskedBy())
	assert.EqualValues(t, 50, q.GetLimit())

	_, log := i.call(i.signIn("auditor"), "GET", "/v1/audit-records?action=search.sites", nil)
	require.Len(t, items(log), 1)
	assert.Equal(t, "case 17-2026, stolen car", items(log)[0]["reason"])
	assert.Equal(t, []any{"north", "refusing", "silent", "strange"}, items(log)[0]["details"].(object)["sites"])

	status, answer = i.call(supervisor, "POST", "/v1/searches/sites", body(object{"site_ids": []any{north}}))
	require.Equal(t, http.StatusOK, status)
	assert.Len(t, items(answer), 1)
	status, _ = i.call(petro, "POST", "/v1/searches/sites", body(object{"site_ids": []any{north, south}}))
	assert.Equal(t, http.StatusNotFound, status, "a site that he does not see")
	for name, bad := range map[string]object{
		"every plate": {"plate": object{"text": "*", "match": "pattern"}},
		"backwards":   {"from": time.Now(), "to": time.Now().Add(-time.Hour)},
		"too many":    {"limit": 101},
		"no reason":   {"reason": "          x"},
	} {
		status, _ = i.call(supervisor, "POST", "/v1/searches/sites", body(bad))
		assert.Equal(t, http.StatusBadRequest, status, name)
	}

	require.NoError(t, i.db.Exec(`DELETE FROM centre`)) // a centre does not take a licence without the exchange
	i.licensed(-100, licence.Video)
	status, answer = i.call(supervisor, "POST", "/v1/searches/sites", body(nil))
	assert.Equal(t, http.StatusForbidden, status)
	assert.Contains(t, answer["detail"], "exchange")
	status, _ = i.call(supervisor, "GET", "/v1/site-alerts", nil)
	assert.Equal(t, http.StatusOK, status, "what the sites report is not a question of the licence")
}
