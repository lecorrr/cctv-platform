// Command bench fills the databases with made-up traffic, measures the searches and judges them by the truth
// behind the traffic. Use a database of its own: it does not clean up.
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"math/rand/v2"
	"os"
	"os/signal"
	"slices"
	"time"

	driver "github.com/ClickHouse/clickhouse-go/v2"
	"github.com/caarlos0/env/v11"
	"github.com/google/uuid"

	"github.com/lecorrr/cctv-platform/internal/clickhouse"
	"github.com/lecorrr/cctv-platform/internal/detection"
	"github.com/lecorrr/cctv-platform/internal/qdrant"
	"github.com/lecorrr/cctv-platform/internal/search"
	"github.com/lecorrr/cctv-platform/internal/sim"
)

const (
	days      = 90
	insertion = 100_000
	rounds    = 40
)

type bench struct {
	events  *clickhouse.Store
	vectors *qdrant.Index
	world   *sim.World
	cameras []uuid.UUID
	end     time.Time
	random  *rand.Rand
	// The vehicles whose plates are searched for, by their true plates: every detection with a plate read.
	truth map[string]map[uuid.UUID]bool
}

func main() {
	log.SetFlags(0)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	if err := run(ctx); err != nil {
		log.Fatal("bench: ", err)
	}
}

func run(ctx context.Context) error {
	detections := flag.Int("detections", 10_000_000, "detections to store in ClickHouse")
	vectors := flag.Int("vectors", 200_000, "of those, the newest ones also stored in Qdrant")
	vehicles := flag.Int("vehicles", 1_000_000, "different vehicles")
	cameraCount := flag.Int("cameras", 200, "cameras")
	flag.Parse()
	cfg, err := env.ParseAs[struct {
		ClickHouse clickhouse.Config
		Qdrant     qdrant.Config
	}]()
	if err != nil {
		return err
	}
	if err := clickhouse.Migrate(ctx, cfg.ClickHouse); err != nil {
		return err
	}
	b := &bench{end: time.Now().UTC().Truncate(time.Hour), random: rand.New(rand.NewPCG(3, 3)), truth: map[string]map[uuid.UUID]bool{}}
	if b.events, err = clickhouse.Open(cfg.ClickHouse); err != nil {
		return err
	}
	if b.vectors, err = qdrant.Open(cfg.Qdrant); err != nil {
		return err
	}
	if err := b.vectors.Setup(ctx); err != nil {
		return err
	}
	for range *cameraCount {
		b.cameras = append(b.cameras, uuid.New())
	}
	b.world = sim.NewWorld(1, *vehicles, b.cameras)
	if err := b.fill(ctx, *detections, *vectors); err != nil {
		return err
	}
	if err := waitForMerges(ctx, cfg.ClickHouse); err != nil {
		return err
	}
	if err := b.measureSearches(ctx); err != nil {
		return err
	}
	if err := b.judgePlates(ctx); err != nil {
		return err
	}
	return b.measureVectors(ctx, *vectors)
}

func (b *bench) fill(ctx context.Context, detections, vectors int) error {
	// Vehicles from the busy end of the list, so that each was seen a few times.
	for i := range 200 {
		b.truth[b.world.Vehicles[i*50].Plate] = map[uuid.UUID]bool{}
	}
	start, begin := time.Now(), b.end.Add(-days*24*time.Hour)
	step := days * 24 * time.Hour / time.Duration(detections)
	batch := make([]detection.Detection, 0, insertion)
	for i := range detections {
		withVector := i >= detections-vectors
		d, v := b.world.Next(begin.Add(time.Duration(i)*step), withVector)
		if seen, chosen := b.truth[v.Plate]; chosen && d.Plate != nil {
			seen[d.ID] = true
		}
		if batch = append(batch, d); len(batch) == insertion || i == detections-1 {
			if err := b.events.Insert(ctx, batch); err != nil {
				return err
			}
			for part := range slices.Chunk(batch, 1000) {
				if err := b.vectors.Upsert(ctx, part); err != nil {
					return err
				}
			}
			batch = batch[:0]
		}
	}
	fmt.Printf("%d detections of %d days, %d vectors, stored in %s\n\n", detections, days, vectors, time.Since(start).Round(time.Second))
	return nil
}

// waitForMerges lets ClickHouse tidy up. In operation this happens all the time, after a fill it is all at once.
func waitForMerges(ctx context.Context, cfg clickhouse.Config) error {
	conn, err := driver.Open(&driver.Options{Addr: []string{cfg.Addr}, Auth: driver.Auth{Database: cfg.Database, Username: cfg.User, Password: cfg.Password}})
	if err != nil {
		return err
	}
	defer conn.Close()
	for quiet := 0; quiet < 5; {
		var merges uint64
		if err := conn.QueryRow(ctx, `SELECT count() FROM system.merges`).Scan(&merges); err != nil {
			return err
		}
		if quiet++; merges > 0 {
			quiet = 0
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
	}
	return nil
}

func (b *bench) query(length time.Duration, cameras int) search.Query {
	to := b.end.Add(-time.Duration(b.random.Int64N(int64(days*24*time.Hour - length + 1))))
	picked := b.cameras
	if cameras < len(b.cameras) {
		from := b.random.IntN(len(b.cameras) - cameras + 1)
		picked = b.cameras[from : from+cameras]
	}
	return search.Query{From: to.Add(-length), To: to, Cameras: picked, Limit: 50}
}

func (b *bench) anyPlate() string {
	return b.world.Vehicles[b.random.IntN(len(b.world.Vehicles)/20)].Plate
}

func (b *bench) measureSearches(ctx context.Context) error {
	const day = 24 * time.Hour
	looks := func(q search.Query) search.Query {
		q.VehicleClasses = []string{"truck"}
		q.Colours = []string{detection.Colours()[b.random.IntN(len(detection.Colours()))]}
		return q
	}
	byPlate := func(p search.PlateQuery) func() search.Query {
		return func() search.Query {
			q := b.query(days*day, len(b.cameras))
			q.Plate = &p
			if p.Match != search.Pattern {
				p.Text = b.anyPlate()
			} else {
				p.Text = "%" + b.anyPlate()[2:6] + "%"
			}
			return q
		}
	}
	fmt.Println("| Search, newest 50 | median, ms | p95, ms |")
	fmt.Println("|---|---:|---:|")
	for _, c := range []struct {
		name string
		make func() search.Query
	}{
		{"one camera, 1 day", func() search.Query { return b.query(day, 1) }},
		{"one camera, 30 days, trucks of one colour", func() search.Query { return looks(b.query(30*day, 1)) }},
		{"10 cameras, 7 days, trucks of one colour", func() search.Query { return looks(b.query(7*day, 10)) }},
		{"all cameras, 1 hour", func() search.Query { return b.query(time.Hour, len(b.cameras)) }},
		{"all cameras, 30 days, trucks of one colour", func() search.Query { return looks(b.query(30*day, len(b.cameras))) }},
		{"all cameras, 90 days, one plate", byPlate(search.PlateQuery{Match: search.Exact})},
		{"all cameras, 90 days, four digits of a plate", byPlate(search.PlateQuery{Match: search.Pattern})},
		{"all cameras, 90 days, a plate or 1 character off", byPlate(search.PlateQuery{Match: search.Similar, MaxDistance: 1})},
		{"all cameras, 90 days, a plate or 2 characters off", byPlate(search.PlateQuery{Match: search.Similar, MaxDistance: 2})},
	} {
		took := make([]time.Duration, rounds)
		for i := range took {
			q := c.make()
			start := time.Now()
			if _, err := b.events.Search(ctx, q); err != nil {
				return fmt.Errorf("%s: %w", c.name, err)
			}
			took[i] = time.Since(start)
		}
		fmt.Printf("| %s | %s | %s |\n", c.name, ms(took, 50), ms(took, 95))
	}
	return nil
}

func (b *bench) judgePlates(ctx context.Context) error {
	fmt.Println("\n| Plate search | sightings found | plates of other vehicles per search |")
	fmt.Println("|---|---:|---:|")
	for _, c := range []struct {
		name  string
		query search.PlateQuery
	}{
		{"exact", search.PlateQuery{Match: search.Exact}},
		{"similar, 1 character", search.PlateQuery{Match: search.Similar, MaxDistance: 1}},
		{"similar, 2 characters", search.PlateQuery{Match: search.Similar, MaxDistance: 2}},
	} {
		found, all, foreign := 0, 0, 0
		for plate, seen := range b.truth {
			c.query.Text = plate
			q := search.Query{From: b.end.Add(-days * 24 * time.Hour), To: b.end, Cameras: b.cameras, Limit: 50_000, Plate: &c.query}
			results, err := b.events.Search(ctx, q)
			if err != nil {
				return err
			}
			others := map[string]bool{}
			for _, r := range results {
				if seen[r.ID] {
					found++
				} else {
					others[r.Plate.Text] = true
				}
			}
			all += len(seen)
			foreign += len(others)
		}
		fmt.Printf("| %s | %.1f%% | %.1f |\n", c.name, 100*float64(found)/float64(all), float64(foreign)/float64(len(b.truth)))
	}
	return nil
}

func (b *bench) measureVectors(ctx context.Context, vectors int) error {
	if vectors == 0 {
		return nil
	}
	fmt.Println("\n| Similar vehicles, top 20 | median, ms | p95, ms | same vehicle on top |")
	fmt.Println("|---|---:|---:|---:|")
	for _, c := range []struct {
		name    string
		cameras int
	}{{"all cameras", len(b.cameras)}, {"10 cameras", 10}, {"one camera", 1}} {
		took := make([]time.Duration, rounds)
		first := 0
		for i := range took {
			v := &b.world.Vehicles[b.random.IntN(1000)]
			cameras := b.cameras[:c.cameras]
			// Two pictures of one vehicle: the search from the first has to find the second.
			seen := make([]detection.Detection, 2)
			for j := range seen {
				seen[j], _ = b.world.See(v, cameras[b.random.IntN(len(cameras))], b.end.Add(-time.Duration(j)*time.Minute), true)
			}
			if err := b.vectors.Upsert(ctx, seen); err != nil {
				return err
			}
			like, err := b.vectors.Find(ctx, seen[0].ID)
			if err != nil {
				return err
			}
			start := time.Now()
			found, err := b.vectors.Similar(ctx, qdrant.Query{Like: like, Cameras: cameras, From: b.end.Add(-days * 24 * time.Hour), To: b.end.Add(time.Hour), Limit: 20})
			if err != nil {
				return err
			}
			took[i] = time.Since(start)
			if slices.ContainsFunc(found, func(m qdrant.Match) bool { return m.ID == seen[1].ID }) {
				first++
			}
		}
		fmt.Printf("| %s | %s | %s | %d of %d |\n", c.name, ms(took, 50), ms(took, 95), first, rounds)
	}
	return nil
}

func ms(took []time.Duration, percentile int) string {
	sorted := slices.Sorted(slices.Values(took))
	at := sorted[min(len(sorted)-1, len(sorted)*percentile/100)]
	return fmt.Sprintf("%.0f", float64(at.Microseconds())/1000)
}
