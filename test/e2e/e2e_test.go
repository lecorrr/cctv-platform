//go:build integration

// Package e2e runs the built programs against real databases and breaks things while traffic flows.
package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lecorrr/cctv-platform/internal/clickhouse"
	"github.com/lecorrr/cctv-platform/internal/detection"
	"github.com/lecorrr/cctv-platform/internal/licence"
	"github.com/lecorrr/cctv-platform/internal/qdrant"
	"github.com/lecorrr/cctv-platform/internal/search"
	"github.com/lecorrr/cctv-platform/internal/sim"
	"github.com/lecorrr/cctv-platform/internal/testenv"
	"github.com/lecorrr/cctv-platform/internal/watchlist"
)

const password = "correct horse battery"

type platform struct {
	t *testing.T
	// Where the programs are.
	bin        string
	nats       *testenv.NATS
	db         *testenv.Postgres
	clickhouse clickhouse.Config
	qdrant     qdrant.Config
	media      testenv.MediaMTX
	videos     string
	vendor     licence.SigningKey
	ports      map[string]int
	running    map[string]*exec.Cmd
}

func build(t *testing.T) *platform {
	t.Helper()
	bin := t.TempDir()
	vendor, err := licence.NewSigningKey("test")
	require.NoError(t, err)
	cmd := exec.Command("go", "build", "-o", bin, "-ldflags", "-X github.com/lecorrr/cctv-platform/internal/licence.vendorKeys="+vendor.Public(), "./cmd/...")
	cmd.Dir = testenv.RepoRoot()
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "%s", out)
	return newPlatform(t, bin, vendor)
}

// another is a second installation of the same programs.
func (p *platform) another() *platform { return newPlatform(p.t, p.bin, p.vendor) }

func newPlatform(t *testing.T, bin string, vendor licence.SigningKey) *platform {
	t.Helper()
	p := &platform{t: t, bin: bin, vendor: vendor, nats: testenv.StartNATS(t), db: testenv.StartPostgres(t),
		clickhouse: testenv.StartClickHouse(t), qdrant: testenv.StartQdrant(t), media: testenv.StartMediaMTX(t), videos: t.TempDir(),
		ports: map[string]int{}, running: map[string]*exec.Cmd{}}
	t.Cleanup(func() {
		for _, cmd := range p.running {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	})
	return p
}

func (p *platform) env(role, user string) []string {
	cfg, media := p.nats.Config(user), p.media.Access(user)
	url := p.db.OwnerURL()
	if role != "" {
		url = p.db.RoleURL(role)
	}
	return append(os.Environ(),
		"DATABASE_URL="+url,
		"NATS_URL="+cfg.URL, "NATS_USER="+cfg.User, "NATS_PASSWORD="+cfg.Password,
		"CLICKHOUSE_ADDR="+p.clickhouse.Addr, "CLICKHOUSE_DATABASE="+p.clickhouse.Database,
		"CLICKHOUSE_USER="+p.clickhouse.User, "CLICKHOUSE_PASSWORD="+p.clickhouse.Password,
		"QDRANT_HOST="+p.qdrant.Host, fmt.Sprintf("QDRANT_PORT=%d", p.qdrant.Port), "QDRANT_API_KEY="+p.qdrant.APIKey, "QDRANT_COLLECTION="+p.qdrant.Collection,
		"MEDIA_CONTROL_URL="+p.media.ControlURL, "MEDIA_PLAYBACK_URL="+p.media.PlaybackURL, "MEDIA_USER="+media.User, "MEDIA_PASSWORD="+media.Password,
		"RECORDINGS_MAX_AGE=1h", "VIDEO_FOLDER="+p.videos, "CAMERA_SECRET="+strings.Repeat("secret", 8),
		"EXCHANGE_SECRET="+strings.Repeat("secret", 8), "UPLINK_INTERVAL=1s", fmt.Sprintf("CENTRE_ADDR=127.0.0.1:%d", p.ports["sites"]),
		"INGEST_DB_PASSWORD=test", "ALERTER_DB_PASSWORD=test", "RECORDER_DB_PASSWORD=test", "API_DB_PASSWORD=test",
		"CENTRE_DB_PASSWORD=test", "UPLINK_DB_PASSWORD=test",
	)
}

func (p *platform) ctl(stdin string, args ...string) string {
	p.t.Helper()
	out, err := p.tryCtl(stdin, args...)
	require.NoError(p.t, err, "cctvctl %s: %s", strings.Join(args, " "), out)
	return out
}

func (p *platform) tryCtl(stdin string, args ...string) (string, error) {
	cmd := exec.Command(filepath.Join(p.bin, "cctvctl"), args...)
	cmd.Env, cmd.Stdin = p.env("", "setup"), strings.NewReader(stdin)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// addDevice returns the key of a new device and the ids of its cameras.
func (p *platform) addDevice(cameras ...string) (key string, ids map[string]uuid.UUID) {
	p.t.Helper()
	args := []string{"device", "add", "-name", "gate server"}
	for _, c := range cameras {
		args = append(args, "-camera", c)
	}
	var device struct {
		Key     string
		Cameras map[string]uuid.UUID
	}
	registered := p.ctl("", args...)
	require.NoError(p.t, json.Unmarshal([]byte(registered), &device), registered)
	return device.Key, device.Cameras
}

// signIn adds a supervisor who sees some camera groups, and returns the token of a session.
func (p *platform) signIn(groups string) string {
	p.t.Helper()
	p.ctl(password+"\n", "user", "add", "-login", "olena", "-role", "supervisor", "-groups", groups)
	return p.call("", "POST", "/v1/sessions", map[string]string{"login": "olena", "password": password})["token"].(string)
}

func (p *platform) watch(token, plate, scope string) uuid.UUID {
	p.t.Helper()
	entry := p.call(token, "POST", "/v1/watch-entries", map[string]string{"plate": plate, "reason": "stolen, case 17-2026", "priority": "high", "scope": scope})
	return uuid.MustParse(entry["id"].(string))
}

func (p *platform) reporter(key string) *sim.Reporter {
	return &sim.Reporter{URL: fmt.Sprintf("http://127.0.0.1:%d", p.ports["ingest"]), Key: key, Client: &http.Client{Timeout: 10 * time.Second}}
}

// stop ends every program as a deployment does.
func (p *platform) stop() {
	p.t.Helper()
	for name, cmd := range p.running {
		require.NoError(p.t, cmd.Process.Signal(syscall.SIGTERM))
		assert.NoError(p.t, cmd.Wait(), "%s must stop cleanly", name)
		delete(p.running, name)
	}
}

func (p *platform) start(name string) {
	p.t.Helper()
	if _, known := p.ports[name]; !known {
		p.ports[name], p.ports[name+" monitor"] = freePort(p.t), freePort(p.t)
	}
	cmd := exec.Command(filepath.Join(p.bin, name))
	cmd.Env = append(p.env("cctv_"+name, name),
		fmt.Sprintf("HTTP_ADDR=127.0.0.1:%d", p.ports[name]), fmt.Sprintf("MONITOR_ADDR=127.0.0.1:%d", p.ports[name+" monitor"]))
	cmd.Stdout, cmd.Stderr = p.t.Output(), p.t.Output()
	require.NoError(p.t, cmd.Start())
	p.running[name] = cmd
	require.EventuallyWithT(p.t, func(c *assert.CollectT) {
		resp, err := http.Get(fmt.Sprintf("http://127.0.0.1:%d/readyz", p.ports[name+" monitor"]))
		if assert.NoError(c, err) {
			defer resp.Body.Close()
			body, _ := io.ReadAll(resp.Body)
			assert.Equal(c, http.StatusOK, resp.StatusCode, "%s", body)
		}
	}, 20*time.Second, 50*time.Millisecond, name)
}

func (p *platform) kill(name string) {
	p.t.Helper()
	require.NoError(p.t, p.running[name].Process.Signal(syscall.SIGKILL))
	_ = p.running[name].Wait()
	delete(p.running, name)
}

func freePort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}

func (p *platform) call(token, method, path string, body any) map[string]any {
	p.t.Helper()
	var decoded map[string]any
	require.NoError(p.t, json.Unmarshal(p.fetch(token, method, path, body), &decoded))
	return decoded
}

func (p *platform) fetch(token, method, path string, body any) []byte {
	p.t.Helper()
	data, err := json.Marshal(body)
	require.NoError(p.t, err)
	req, err := http.NewRequest(method, fmt.Sprintf("http://127.0.0.1:%d%s", p.ports["api"], path), bytes.NewReader(data))
	require.NoError(p.t, err)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	require.NoError(p.t, err)
	defer resp.Body.Close()
	answer, err := io.ReadAll(resp.Body)
	require.NoError(p.t, err)
	require.Less(p.t, resp.StatusCode, 300, "%s %s: %s", method, path, answer)
	return answer
}

func TestNothingIsLostOrCountedTwice(t *testing.T) {
	p := build(t)
	p.ctl("", "setup")
	p.ctl("", "setup") // it can run on every deployment

	key, ids := p.addDevice("north 1=north", "north 2=north", "south 1=south")
	for _, name := range []string{"ingest", "indexer", "alerter", "api"} {
		p.start(name)
	}
	token := p.signIn("north,south")

	cameras := []uuid.UUID{ids["north 1"], ids["north 2"], ids["south 1"]}
	world := sim.NewWorld(7, 300, cameras)
	var watched []watchlist.Entry
	for i := range 20 {
		plate := world.Vehicles[i*3].Plate
		watched = append(watched, watchlist.Entry{ID: p.watch(token, plate, "local"), Plate: plate})
	}
	time.Sleep(300 * time.Millisecond) // the alerter reloads the list within milliseconds
	list := watchlist.NewList(watched)

	reporter := p.reporter(key)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	const batches, batchSize = 80, 50
	want := map[uuid.UUID]detection.Detection{}
	wantSightings := map[string]int{}
	begin := time.Now().UTC().Add(-time.Hour).Truncate(time.Millisecond)
	for i := range batches {
		batch := make([]detection.Detection, batchSize)
		for j := range batch {
			d, _ := world.Next(begin.Add(time.Duration(i*batchSize+j)*500*time.Millisecond), true)
			batch[j], want[d.ID] = d, d
			if d.Plate != nil {
				for _, m := range list.Find(d.Plate.Text, d.Plate.Confidence, d.SeenAt) {
					wantSightings[m.Entry.Plate]++
				}
			}
		}
		rejected, err := reporter.Report(ctx, batch)
		require.NoError(t, err)
		require.Zero(t, rejected)
		if i%10 == 3 { // the answer got lost on the way, so the device reports again
			_, err := reporter.Report(ctx, batch)
			require.NoError(t, err)
		}
		switch i {
		case 15:
			p.kill("indexer")
		case 25:
			p.start("indexer")
		case 35:
			p.kill("alerter")
		case 40:
			p.nats.Stop()
			go func() { time.Sleep(time.Second); p.nats.Start() }()
		case 50:
			p.start("alerter")
		}
	}
	require.NotEmpty(t, wantSightings)
	t.Logf("%d detections reported, %d of the 20 watched plates were seen", len(want), len(wantSightings))

	events, err := clickhouse.Open(p.clickhouse)
	require.NoError(t, err)
	defer events.Close()
	everything := func() map[uuid.UUID]detection.Detection {
		found := map[uuid.UUID]detection.Detection{}
		q := search.Query{From: begin, To: time.Now(), Cameras: cameras, Limit: 10_000}
		results, err := events.Search(ctx, q)
		require.NoError(t, err)
		for _, r := range results {
			_, twice := found[r.ID]
			require.False(t, twice, "%s is found twice", r.ID)
			found[r.ID] = r.Detection
		}
		return found
	}
	var got map[uuid.UUID]detection.Detection
	require.Eventually(t, func() bool { got = everything(); return len(got) >= len(want) }, 90*time.Second, 500*time.Millisecond)
	require.Len(t, got, len(want))
	for id, d := range want {
		g := got[id]
		assert.Equal(t, d.Plate, g.Plate)
		assert.Equal(t, d.SeenAt, g.SeenAt)
	}

	vectors, err := qdrant.Open(p.qdrant)
	require.NoError(t, err)
	defer vectors.Close()
	require.Eventually(t, func() bool {
		for id := range want {
			if _, err := vectors.Find(ctx, id); err != nil {
				return false
			}
		}
		return true
	}, 60*time.Second, time.Second, "every detection has its vector")

	sightings := func() map[string]int {
		counted, cursor := map[string]int{}, ""
		for {
			page := p.call(token, "GET", "/v1/alerts?limit=200"+cursor, nil)
			for _, item := range page["items"].([]any) {
				a := item.(map[string]any)
				counted[a["plate_watched"].(string)] += int(a["sightings"].(float64))
			}
			next, more := page["next_cursor"].(string)
			if !more {
				return counted
			}
			cursor = "&cursor=" + next
		}
	}
	require.EventuallyWithT(t, func(c *assert.CollectT) { assert.Equal(c, wantSightings, sightings()) }, 90*time.Second, 500*time.Millisecond)

	// An acknowledgement that got lost with NATS brings its messages again after a while.
	require.EventuallyWithT(t, func(c *assert.CollectT) {
		status := p.ctl("", "status")
		for _, line := range []string{"4000 detections in the stream", "4000 in ClickHouse, 0 wait", "4000 vectors in Qdrant, 0 wait", "\n0 wait for the watchlist", "\n0 dead letters"} {
			assert.Contains(c, status, line)
		}
	}, 90*time.Second, time.Second)
	assert.Contains(t, p.ctl("", "audit", "verify"), "the chain is intact")
	p.stop()
}
