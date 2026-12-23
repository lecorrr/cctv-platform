//go:build integration

package clickhouse_test

import (
	"encoding/json"
	"fmt"
	"slices"
	"testing"
	"time"

	driver "github.com/ClickHouse/clickhouse-go/v2"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lecorrr/cctv-platform/internal/clickhouse"
	"github.com/lecorrr/cctv-platform/internal/detection"
	"github.com/lecorrr/cctv-platform/internal/search"
	"github.com/lecorrr/cctv-platform/internal/testenv"
)

var (
	gate, bridge = uuid.New(), uuid.New()
	now          = time.Now().UTC().Truncate(time.Millisecond)
)

func open(t *testing.T) (*clickhouse.Store, clickhouse.Config) {
	t.Helper()
	cfg := testenv.StartClickHouse(t)
	store, err := clickhouse.Open(cfg)
	require.NoError(t, err)
	t.Cleanup(func() { store.Close() })
	return store, cfg
}

func seen(camera uuid.UUID, ago time.Duration, plate, class, colour string) detection.Detection {
	d := detection.Detection{
		ID: uuid.New(), CameraID: camera, DeviceID: uuid.New(), SeenAt: now.Add(-ago), ReceivedAt: now,
		VehicleClass: class, Colour: colour, SnapshotKey: "a.jpg",
	}
	if plate != "" {
		d.Plate = &detection.PlateRead{Text: plate, Confidence: 0.9}
	}
	return d
}

func all() search.Query {
	return search.Query{From: now.Add(-60 * 24 * time.Hour), To: now.Add(time.Hour), Cameras: []uuid.UUID{gate, bridge}, Limit: 50}
}

func ids(found []search.Result) []uuid.UUID {
	out := make([]uuid.UUID, len(found))
	for i, r := range found {
		out[i] = r.ID
	}
	return out
}

func TestSearchByCameraTimeAndLooks(t *testing.T) {
	store, _ := open(t)
	redTruck := seen(gate, time.Hour, "AA1234BB", "truck", "red")
	oldRedTruck := seen(bridge, 40*24*time.Hour, "", "truck", "red")
	blueCar := seen(gate, 2*time.Hour, "KA0001AA", "car", "blue")
	require.NoError(t, store.Insert(t.Context(), []detection.Detection{redTruck, oldRedTruck, blueCar}))

	for name, tt := range map[string]struct {
		change func(*search.Query)
		want   []detection.Detection
	}{
		"everything, newest first": {func(*search.Query) {}, []detection.Detection{redTruck, blueCar, oldRedTruck}},
		"class and colour":         {func(q *search.Query) { q.VehicleClasses, q.Colours = []string{"truck"}, []string{"red"} }, []detection.Detection{redTruck, oldRedTruck}},
		"one camera":               {func(q *search.Query) { q.Cameras = []uuid.UUID{bridge} }, []detection.Detection{oldRedTruck}},
		"no camera":                {func(q *search.Query) { q.Cameras = nil }, nil},
		"the range is half-open":   {func(q *search.Query) { q.From, q.To = blueCar.SeenAt, redTruck.SeenAt }, []detection.Detection{blueCar}},
		"limit":                    {func(q *search.Query) { q.Limit = 1 }, []detection.Detection{redTruck}},
	} {
		t.Run(name, func(t *testing.T) {
			q := all()
			tt.change(&q)
			found, err := store.Search(t.Context(), q)
			require.NoError(t, err)
			require.Len(t, found, len(tt.want))
			for i, want := range tt.want {
				assert.Equal(t, want, found[i].Detection)
			}
		})
	}
}

func TestSearchByPlate(t *testing.T) {
	store, _ := open(t)
	plates := map[string]detection.Detection{}
	for i, plate := range []string{"AA1234BB", "AA1235BB", "AA12348B", "AAI2348B", "KA9999KA", "BC1234CC"} {
		plates[plate] = seen(gate, time.Duration(i+1)*time.Hour, plate, "car", "white")
	}
	require.NoError(t, store.Insert(t.Context(), slices.Collect(func(yield func(detection.Detection) bool) {
		for _, d := range plates {
			if !yield(d) {
				return
			}
		}
	})))

	for name, tt := range map[string]struct {
		query search.PlateQuery
		want  map[string]int
	}{
		"exact":           {search.PlateQuery{Text: "AA1234BB", Match: search.Exact}, map[string]int{"AA1234BB": 0}},
		"pattern":         {search.PlateQuery{Text: "%1234%", Match: search.Pattern}, map[string]int{"AA1234BB": 0, "BC1234CC": 0, "AA12348B": 0}},
		"one digit off":   {search.PlateQuery{Text: "AA1236BB", Match: search.Similar, MaxDistance: 1}, map[string]int{"AA1234BB": 1, "AA1235BB": 1}},
		"two look-alikes": {search.PlateQuery{Text: "AA1234BB", Match: search.Similar, MaxDistance: 1}, map[string]int{"AA1234BB": 0, "AA1235BB": 1, "AA12348B": 1, "AAI2348B": 2}},
		"nothing":         {search.PlateQuery{Text: "XX0000XX", Match: search.Similar, MaxDistance: 2}, map[string]int{}},
	} {
		t.Run(name, func(t *testing.T) {
			q := all()
			q.Plate = &tt.query
			found, err := store.Search(t.Context(), q)
			require.NoError(t, err)
			got := map[string]int{}
			for _, r := range found {
				got[r.Plate.Text] = *r.PlateDistance
				assert.Equal(t, plates[r.Plate.Text], r.Detection)
			}
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestABroadPatternIsRefused(t *testing.T) {
	store, _ := open(t)
	many := make([]detection.Detection, 0, 1100)
	for range 1100 {
		many = append(many, seen(gate, time.Minute, "AA"+uuid.NewString()[:6], "car", "white"))
	}
	require.NoError(t, store.Insert(t.Context(), many))
	q := all()
	q.Plate = &search.PlateQuery{Text: "AA%", Match: search.Pattern}
	_, err := store.Search(t.Context(), q)
	assert.ErrorIs(t, err, search.ErrInvalid)
}

func TestPagesNeitherSkipNorRepeat(t *testing.T) {
	store, _ := open(t)
	var batch []detection.Detection
	for i := range 95 {
		// Groups of ten share one moment, so a page often ends inside a group.
		batch = append(batch, seen(gate, time.Duration(i/10)*9*time.Hour, "AA1234BB", "car", "white"))
	}
	require.NoError(t, store.Insert(t.Context(), batch))
	for name, plate := range map[string]*search.PlateQuery{"by looks": nil, "by plate": {Text: "AA1234BB", Match: search.Exact}} {
		t.Run(name, func(t *testing.T) {
			q := all()
			q.Limit, q.Plate = 7, plate
			var got []uuid.UUID
			for {
				found, err := store.Search(t.Context(), q)
				require.NoError(t, err)
				got = append(got, ids(found)...)
				if len(found) < q.Limit {
					break
				}
				last := found[len(found)-1].Position()
				q.Before = &last
			}
			assert.Len(t, got, 95)
			want := make([]uuid.UUID, len(batch))
			for i, d := range batch {
				want[i] = d.ID
			}
			assert.ElementsMatch(t, want, got)
		})
	}
}

func TestADetectionInsertedTwiceIsFoundOnce(t *testing.T) {
	store, _ := open(t)
	d := seen(gate, time.Hour, "AA1234BB", "car", "white")
	require.NoError(t, store.Insert(t.Context(), []detection.Detection{d}))
	require.NoError(t, store.Insert(t.Context(), []detection.Detection{d, seen(gate, 2*time.Hour, "", "car", "white")}))
	found, err := store.Search(t.Context(), all())
	require.NoError(t, err)
	assert.Len(t, found, 2)
	q := all()
	q.Plate = &search.PlateQuery{Text: "AA1234BB", Match: search.Exact}
	found, err = store.Search(t.Context(), q)
	require.NoError(t, err)
	assert.Len(t, found, 1)
	found, err = store.Get(t.Context(), []clickhouse.Key{{CameraID: d.CameraID, SeenAt: d.SeenAt, ID: d.ID}, {CameraID: d.CameraID, SeenAt: d.SeenAt, ID: uuid.New()}})
	require.NoError(t, err)
	require.Len(t, found, 1)
	assert.Equal(t, d, found[0].Detection)
	count, err := store.Count(t.Context())
	require.NoError(t, err)
	assert.EqualValues(t, 2, count)
}

func TestSearchTextCannotLeaveItsPlace(t *testing.T) {
	store, _ := open(t)
	require.NoError(t, store.Insert(t.Context(), []detection.Detection{seen(gate, time.Hour, "AA1234BB", "car", "white")}))
	q := all()
	q.Colours = []string{`white') OR ('1' = '1`}
	found, err := store.Search(t.Context(), q)
	require.NoError(t, err)
	assert.Empty(t, found)
}

func TestRetentionMatchesTheLongestSearch(t *testing.T) {
	_, cfg := open(t)
	conn, err := driver.Open(&driver.Options{Addr: []string{cfg.Addr}, Auth: driver.Auth{Database: cfg.Database, Username: cfg.User, Password: cfg.Password}})
	require.NoError(t, err)
	defer conn.Close()
	rows, err := conn.Query(t.Context(), `SELECT name, engine_full FROM system.tables WHERE database = currentDatabase() AND engine LIKE '%MergeTree' AND name NOT LIKE 'goose%'`)
	require.NoError(t, err)
	defer rows.Close()
	tables := 0
	for ; rows.Next(); tables++ {
		var name, engine string
		require.NoError(t, rows.Scan(&name, &engine))
		assert.Contains(t, engine, fmt.Sprintf("toIntervalDay(%d)", search.MaxRange/(24*time.Hour)), name)
	}
	require.NoError(t, rows.Err())
	assert.Equal(t, 3, tables)
}

func TestADiagnosisHasNoPlates(t *testing.T) {
	store, _ := open(t)
	require.NoError(t, store.Insert(t.Context(), []detection.Detection{seen(gate, time.Minute, "AA1234BB", "car", "red")}))
	_, err := store.Search(t.Context(), all())
	require.NoError(t, err)
	found, err := store.Diagnose(t.Context())
	require.NoError(t, err)
	text, err := json.Marshal(found)
	require.NoError(t, err)
	assert.Contains(t, string(text), `"table":"detections","rows":1`)
	assert.NotContains(t, string(text), "AA1234BB")
}
