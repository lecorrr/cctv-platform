//go:build integration

package e2e

import (
	"bufio"
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lecorrr/cctv-platform/internal/detection"
	"github.com/lecorrr/cctv-platform/internal/sim"
	"github.com/lecorrr/cctv-platform/internal/testenv"
	"github.com/lecorrr/cctv-platform/internal/watchlist"
)

// join lets a site join the centre as two administrators would, with a file each way.
func (p *platform) join(site *platform, name string) {
	p.t.Helper()
	request := site.ctl("", "uplink", "request")
	answer := p.ctl(request, "site", "add", "-name", name)
	_, answer, _ = strings.Cut(answer, "\n{") // before it stands what the administrator reads
	joined := site.ctl("{"+answer, "uplink", "join")
	fingerprint := func(text string) string {
		_, after, _ := strings.Cut(text, "fingerprint")
		_, after, _ = strings.Cut(after, " ")
		return strings.TrimSpace(strings.TrimPrefix(after, "is"))
	}
	assert.Equal(p.t, fingerprint(p.ctl("", "centre", "show")), fingerprint(joined))
}

// ofTheCentre is how the alerts on plates of the centre stand, at the site and at the centre.
const (
	atTheSite = `SELECT coalesce(json_agg(x), '[]')::text FROM (
		SELECT a.id, a.version, a.sightings, a.status, a.outcome FROM alerts a JOIN watch_entries w ON w.id = a.watch_entry_id
		WHERE w.centre_user IS NOT NULL ORDER BY a.id) x`
	atTheCentre = `SELECT coalesce(json_agg(x), '[]')::text FROM (
		SELECT alert_id AS id, version, sightings, status, outcome FROM site_alerts ORDER BY alert_id) x`
)

func (p *platform) read(sql string) string {
	p.t.Helper()
	var text string
	p.db.Value(&text, sql)
	return text
}

func TestACentreAndItsSite(t *testing.T) {
	kyiv := build(t)
	centre := kyiv.another()
	centre.ports["sites"] = freePort(t)
	line := testenv.NewCable(t, fmt.Sprintf("127.0.0.1:%d", centre.ports["sites"]))
	for _, p := range []*platform{centre, kyiv} {
		p.ctl("", "setup")
	}
	centre.ctl("", "centre", "make", "-address", line.Addr())
	key, ids := kyiv.addDevice("north 1=north", "south 1=south")
	for _, name := range []string{"api", "centre"} {
		centre.start(name)
	}
	for _, name := range []string{"ingest", "indexer", "alerter", "api", "uplink"} {
		kyiv.start(name)
	}
	_, err := kyiv.tryCtl("", "uplink", "show")
	require.Error(t, err, "it stands alone")
	centre.join(kyiv, "Kyiv")
	atCentre, atSite := centre.signIn("Kyiv"), kyiv.signIn("north,south")
	require.EventuallyWithT(t, func(c *assert.CollectT) {
		assert.Contains(c, kyiv.ctl("", "uplink", "show"), "in touch, last")
		assert.Contains(c, centre.ctl("", "site", "list"), "online,")
	}, 20*time.Second, 200*time.Millisecond)
	announced := centre.listen(atCentre)

	// The simulator's vehicles 0 to 19 are for the centre, and 10 to 29 for the site itself.
	world := sim.NewWorld(7, 300, []uuid.UUID{ids["north 1"], ids["south 1"]})
	var shared []watchlist.Entry
	for i := range 20 {
		plate := world.Vehicles[i].Plate
		shared = append(shared, watchlist.Entry{ID: centre.watch(atCentre, plate, "shared"), Plate: plate})
	}
	for i := range 20 {
		kyiv.watch(atSite, world.Vehicles[i+10].Plate, "local")
	}
	inForce := func() (plates int) {
		kyiv.db.Value(&plates, `SELECT count(*) FROM watch_entries WHERE centre_user IS NOT NULL AND removed_at IS NULL`)
		return plates
	}
	require.Eventually(t, func() bool { return inForce() == 20 }, 10*time.Second, 20*time.Millisecond)
	time.Sleep(300 * time.Millisecond) // the alerter reloads the list within milliseconds

	list, want := watchlist.NewList(shared), 0
	reporter, begin := kyiv.reporter(key), time.Now().UTC().Add(-time.Hour).Truncate(time.Millisecond)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	const batches, batchSize = 60, 50
	for i := range batches {
		batch := make([]detection.Detection, batchSize)
		for j := range batch {
			batch[j], _ = world.Next(begin.Add(time.Duration(i*batchSize+j)*500*time.Millisecond), true)
			if read := batch[j].Plate; read != nil {
				want += len(list.Find(read.Text, read.Confidence, batch[j].SeenAt))
			}
		}
		rejected, err := reporter.Report(ctx, batch)
		require.NoError(t, err)
		require.Zero(t, rejected)
		time.Sleep(50 * time.Millisecond) // so that alerts flow while things break
		switch i {
		case 10:
			line.Cut()
		case 20:
			line.Mend()
		case 30:
			centre.kill("centre")
		case 35:
			centre.start("centre")
		case 40:
			kyiv.kill("uplink")
		case 45:
			kyiv.start("uplink")
		case 50:
			centre.nats.Stop()
			go func() { time.Sleep(time.Second); centre.nats.Start() }()
		}
	}
	require.Positive(t, want)
	require.EventuallyWithT(t, func(c *assert.CollectT) {
		var sightings int
		kyiv.db.Value(&sightings, `SELECT coalesce(sum(sightings), 0) FROM alerts a JOIN watch_entries w ON w.id = a.watch_entry_id WHERE w.centre_user IS NOT NULL`)
		assert.Equal(c, want, sightings)
		assert.Equal(c, kyiv.read(atTheSite), centre.read(atTheCentre))
	}, 60*time.Second, 500*time.Millisecond)
	alerts := centre.call(atCentre, "GET", "/v1/site-alerts?limit=200", nil)["items"].([]any)
	t.Logf("%d sightings of the centre's plates in %d alerts", want, len(alerts))
	require.NotEmpty(t, alerts)

	// What the operators at the site do is seen at the centre, also when the site was cut off meanwhile.
	line.Cut()
	for i, item := range alerts {
		path := "/v1/alerts/" + item.(map[string]any)["id"].(string)
		kyiv.call(atSite, "POST", path+"/acknowledge", nil)
		if i%2 == 0 {
			kyiv.call(atSite, "POST", path+"/close", map[string]string{"outcome": "confirmed", "note": "handed over"})
		}
	}
	gone := shared[0]
	centre.fetch(atCentre, "DELETE", "/v1/watch-entries/"+gone.ID.String(), nil)
	centre.watch(atCentre, "KA0001AA", "shared")
	line.Mend()
	require.EventuallyWithT(t, func(c *assert.CollectT) {
		assert.Equal(c, kyiv.read(atTheSite), centre.read(atTheCentre))
		var plates string
		kyiv.db.Value(&plates, `SELECT string_agg(plate, ',') FROM watch_entries WHERE centre_user IS NOT NULL AND removed_at IS NULL`)
		assert.Contains(c, plates, "KA0001AA")
		assert.NotContains(c, plates, gone.Plate)
	}, 30*time.Second, 200*time.Millisecond)
	assert.Equal(t, 20, inForce())
	require.Eventually(t, func() bool { return announced.Load() >= int64(2*len(alerts)) }, 10*time.Second, 100*time.Millisecond, "the operators of the centre heard of it at once")

	// Somebody at the centre looks for a vehicle.
	last := world.Vehicles[12].Plate
	var seen int
	require.EventuallyWithT(t, func(c *assert.CollectT) {
		answer := centre.call(atCentre, "POST", "/v1/searches/sites", map[string]any{"from": begin, "to": time.Now(), "reason": "wanted, case 5-2026",
			"plate": map[string]string{"text": last, "match": "exact"}, "limit": 100})
		result := answer["items"].([]any)[0].(map[string]any)
		assert.Equal(c, "answered", result["state"])
		here := kyiv.call(atSite, "POST", "/v1/searches/detections", map[string]any{"from": begin, "to": time.Now(), "reason": "wanted, case 5-2026",
			"plate": map[string]string{"text": last, "match": "exact"}, "limit": 100})
		for _, d := range here["items"].([]any) {
			delete(d.(map[string]any), "snapshot_key") // the pictures stay at the site
		}
		assert.Equal(c, here["items"], result["detections"], "it finds what the site itself finds")
		seen = len(result["detections"].([]any))
		assert.NotZero(c, seen)
	}, 30*time.Second, 500*time.Millisecond)
	t.Logf("%s was seen %d times", last, seen)
	kyiv.ctl("", "uplink", "searches", "off")
	answer := centre.call(atCentre, "POST", "/v1/searches/sites", map[string]any{"from": begin, "to": time.Now(), "reason": "wanted, case 5-2026"})
	assert.Equal(t, "refused", answer["items"].([]any)[0].(map[string]any)["state"])

	assert.Contains(t, kyiv.ctl("", "status"), "centre: in touch")
	assert.Contains(t, centre.ctl("", "status"), "site Kyiv: online")
	for _, p := range []*platform{centre, kyiv} {
		assert.Contains(t, p.ctl("", "audit", "verify"), "the chain is intact")
	}
	centre.ctl("", "site", "remove", "-name", "Kyiv")
	require.EventuallyWithT(t, func(c *assert.CollectT) { assert.Contains(c, kyiv.ctl("", "uplink", "show"), "NOT in touch") }, 20*time.Second, 200*time.Millisecond)
	kyiv.ctl("", "uplink", "leave")
	assert.Zero(t, inForce())
	centre.stop()
	kyiv.stop()
}

// listen counts what the operators of a centre hear of its sites, until the test ends.
func (p *platform) listen(token string) *atomic.Int64 {
	p.t.Helper()
	count := new(atomic.Int64)
	follow := func(last string) string {
		req, err := http.NewRequestWithContext(p.t.Context(), "GET", fmt.Sprintf("http://127.0.0.1:%d/v1/alerts/stream", p.ports["api"]), nil)
		if err != nil {
			return last
		}
		req.Header.Set("Authorization", "Bearer "+token)
		if last != "" {
			req.Header.Set("Last-Event-ID", last)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return last
		}
		defer resp.Body.Close()
		for lines := bufio.NewScanner(resp.Body); lines.Scan(); {
			if id, ok := strings.CutPrefix(lines.Text(), "id: "); ok {
				last = id
			}
			if lines.Text() == "event: site-alert" {
				count.Add(1)
			}
		}
		return last
	}
	go func() {
		for last := ""; p.t.Context().Err() == nil; time.Sleep(200 * time.Millisecond) {
			last = follow(last)
		}
	}()
	return count
}
