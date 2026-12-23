// Package clickhouse keeps the detections and answers searches over them.
package clickhouse

import (
	"context"
	"embed"
	"fmt"
	"io/fs"
	"strings"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	"github.com/google/uuid"
	"github.com/pressly/goose/v3"

	"github.com/lecorrr/cctv-platform/internal/detection"
	"github.com/lecorrr/cctv-platform/internal/plate"
	"github.com/lecorrr/cctv-platform/internal/search"
)

type Config struct {
	Addr     string `env:"CLICKHOUSE_ADDR,required"`
	Database string `env:"CLICKHOUSE_DATABASE" envDefault:"cctv"`
	User     string `env:"CLICKHOUSE_USER,required"`
	Password string `env:"CLICKHOUSE_PASSWORD,required,unset"`
}

//go:embed migrations/*.sql
var migrationFiles embed.FS

type Store struct {
	conn driver.Conn
}

func options(cfg Config) *clickhouse.Options {
	return &clickhouse.Options{
		Addr:        []string{cfg.Addr},
		Auth:        clickhouse.Auth{Database: cfg.Database, Username: cfg.User, Password: cfg.Password},
		Compression: &clickhouse.Compression{Method: clickhouse.CompressionLZ4},
		DialTimeout: 5 * time.Second,
		ReadTimeout: 30 * time.Second,
	}
}

// Open does not wait for the server; the first query does.
func Open(cfg Config) (*Store, error) {
	conn, err := clickhouse.Open(options(cfg))
	if err != nil {
		return nil, fmt.Errorf("ClickHouse: %w", err)
	}
	return &Store{conn: conn}, nil
}

func (s *Store) Close() error { return s.conn.Close() }

func (s *Store) Ping(ctx context.Context) error {
	if err := s.conn.Ping(ctx); err != nil {
		return fmt.Errorf("ClickHouse: %w", err)
	}
	return nil
}

func Migrate(ctx context.Context, cfg Config) error {
	db := clickhouse.OpenDB(options(cfg))
	defer db.Close()
	files, err := fs.Sub(migrationFiles, "migrations")
	if err != nil {
		return err
	}
	provider, err := goose.NewProvider(goose.DialectClickHouse, db, files)
	if err != nil {
		return fmt.Errorf("ClickHouse migrations: %w", err)
	}
	if _, err := provider.Up(ctx); err != nil {
		return fmt.Errorf("ClickHouse migrations: %w", err)
	}
	return nil
}

// Insert may be repeated with the same detections: rows with the same id count once.
func (s *Store) Insert(ctx context.Context, detections []detection.Detection) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	batch, err := s.conn.PrepareBatch(ctx, `INSERT INTO detections (id, camera_id, device_id, seen_at, received_at, plate,
		plate_confidence, vehicle_class, colour, snapshot_key)`)
	if err != nil {
		return fmt.Errorf("ClickHouse insert: %w", err)
	}
	defer batch.Close()
	for _, d := range detections {
		var read detection.PlateRead
		if d.Plate != nil {
			read = *d.Plate
		}
		err := batch.Append(d.ID, d.CameraID, d.DeviceID, d.SeenAt, d.ReceivedAt, read.Text, read.Confidence,
			d.VehicleClass, d.Colour, d.SnapshotKey)
		if err != nil {
			return fmt.Errorf("ClickHouse insert: %w", err)
		}
	}
	if err := batch.Send(); err != nil {
		return fmt.Errorf("ClickHouse insert: %w", err)
	}
	return nil
}

// Count returns how many different detections are stored. It reads all of them, so it is for the administrator.
func (s *Store) Count(ctx context.Context) (uint64, error) {
	var count uint64
	// The merge that drops repeated rows happens inside a partition, never across them.
	err := s.conn.QueryRow(ctx, `SELECT count() FROM detections FINAL SETTINGS do_not_merge_across_partitions_select_final = 1`).Scan(&count)
	if err != nil {
		return 0, fmt.Errorf("ClickHouse count: %w", err)
	}
	return count, nil
}

// maxPlates is how many different plates a pattern may match before it is refused as too broad.
const maxPlates = 1000

// Search returns up to q.Limit detections, the newest first.
func (s *Store) Search(ctx context.Context, q search.Query) ([]search.Result, error) {
	if len(q.Cameras) == 0 {
		return nil, nil
	}
	if q.Plate == nil {
		return s.searchDetections(ctx, q)
	}
	distances, err := s.findPlates(ctx, *q.Plate, q.From)
	if err != nil || len(distances) == 0 {
		return nil, err
	}
	plates := make([]string, 0, len(distances))
	for p := range distances {
		plates = append(plates, p)
	}
	found, err := s.page(ctx, "plate_sightings", q, search.Window{From: q.From, To: q.To}, q.Limit, plates)
	if err != nil {
		return nil, err
	}
	for i := range found {
		distance := distances[found[i].Plate.Text]
		found[i].PlateDistance = &distance
	}
	return found, nil
}

func (s *Store) searchDetections(ctx context.Context, q search.Query) ([]search.Result, error) {
	var found []search.Result
	to := q.To
	if q.Before != nil && q.Before.SeenAt.Before(to) {
		to = q.Before.SeenAt.Add(time.Millisecond) // the position itself is excluded by its id
	}
	for w := range search.Windows(q.From, to) {
		part, err := s.page(ctx, "detections", q, w, q.Limit-len(found), nil)
		if err != nil {
			return nil, err
		}
		if found = append(found, part...); len(found) >= q.Limit {
			break
		}
	}
	return found, nil
}

func (s *Store) page(ctx context.Context, table string, q search.Query, w search.Window, limit int, plates []string) ([]search.Result, error) {
	where := []string{"camera_id IN (@cameras)", "seen_at >= @from", "seen_at < @to"}
	args := []any{
		clickhouse.Named("cameras", q.Cameras), milliseconds("from", w.From), milliseconds("to", w.To), clickhouse.Named("limit", limit),
	}
	add := func(condition string, more ...any) {
		where = append(where, condition)
		args = append(args, more...)
	}
	if plates != nil {
		add("plate IN (@plates)", clickhouse.Named("plates", plates))
	}
	if len(q.VehicleClasses) > 0 {
		add("vehicle_class IN (@classes)", clickhouse.Named("classes", q.VehicleClasses))
	}
	if len(q.Colours) > 0 {
		add("colour IN (@colours)", clickhouse.Named("colours", q.Colours))
	}
	if q.Before != nil {
		add("(seen_at, id) < (@before, @beforeID)", milliseconds("before", q.Before.SeenAt), clickhouse.Named("beforeID", q.Before.ID))
	}
	return s.read(ctx, `SELECT `+resultColumns+` FROM `+table+` WHERE `+strings.Join(where, " AND ")+`
		ORDER BY seen_at DESC, id DESC LIMIT 1 BY id LIMIT @limit`, args...)
}

// Key is the sort key of a detection, which finds it without a scan.
type Key struct {
	CameraID uuid.UUID
	SeenAt   time.Time
	ID       uuid.UUID
}

// Get returns the detections that exist, in no particular order.
func (s *Store) Get(ctx context.Context, keys []Key) ([]search.Result, error) {
	if len(keys) == 0 {
		return nil, nil
	}
	tuples := make([]clickhouse.GroupSet, len(keys))
	for i, k := range keys {
		tuples[i] = clickhouse.GroupSet{Value: []any{k.CameraID, k.SeenAt.UnixMilli(), k.ID}}
	}
	return s.read(ctx, `SELECT `+resultColumns+` FROM detections
		WHERE (camera_id, toUnixTimestamp64Milli(seen_at), id) IN (@keys) LIMIT 1 BY id`, clickhouse.Named("keys", tuples))
}

const resultColumns = `id, camera_id, device_id, seen_at, received_at, plate, plate_confidence, vehicle_class, colour, snapshot_key`

func (s *Store) read(ctx context.Context, sql string, args ...any) ([]search.Result, error) {
	rows, err := s.conn.Query(ctx, sql, args...)
	if err != nil {
		return nil, fmt.Errorf("ClickHouse search: %w", err)
	}
	defer rows.Close()
	var found []search.Result
	for rows.Next() {
		d, err := scan(rows)
		if err != nil {
			return nil, fmt.Errorf("ClickHouse search: %w", err)
		}
		found = append(found, search.Result{Detection: d})
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("ClickHouse search: %w", err)
	}
	return found, nil
}

// scan reads the resultColumns.
func scan(rows driver.Rows) (detection.Detection, error) {
	var d detection.Detection
	var read detection.PlateRead
	err := rows.Scan(&d.ID, &d.CameraID, &d.DeviceID, &d.SeenAt, &d.ReceivedAt, &read.Text, &read.Confidence,
		&d.VehicleClass, &d.Colour, &d.SnapshotKey)
	if read.Text != "" {
		d.Plate = &read
	}
	return d, err
}

// findPlates returns the recorded plates that the query means, with the number of characters that differ.
func (s *Store) findPlates(ctx context.Context, q search.PlateQuery, since time.Time) (map[string]int, error) {
	var condition string
	args := []any{clickhouse.Named("text", q.Text), milliseconds("since", since), clickhouse.Named("limit", maxPlates+1)}
	switch q.Match {
	case search.Exact:
		return map[string]int{q.Text: 0}, nil
	case search.Pattern:
		condition = `plate LIKE @text`
	case search.Similar:
		// Two misread characters of a kind that readers confuse are likelier than one other wrong character.
		const lookalike = `translate(plate, @confusable, @representative) = @skeleton`
		condition = `(distance <= @distance OR ` + lookalike + `)`
		if parts := plate.Parts(q.Text, q.MaxDistance); parts != nil {
			condition = `(multiSearchAny(plate, @parts) OR ` + lookalike + `) AND ` + condition
			args = append(args, clickhouse.Named("parts", parts))
		}
		confusable, representative := plate.Confusable()
		args = append(args, clickhouse.Named("distance", q.MaxDistance), clickhouse.Named("confusable", confusable),
			clickhouse.Named("representative", representative), clickhouse.Named("skeleton", plate.Skeleton(q.Text)))
	default:
		return nil, fmt.Errorf("%w: plate match %q", search.ErrInvalid, q.Match)
	}
	rows, err := s.conn.Query(ctx, `
		SELECT DISTINCT plate, toUInt8(`+distanceTo(q.Match)+`) AS distance FROM plates
		WHERE last_seen >= @since AND `+condition+` ORDER BY distance, plate LIMIT @limit`, args...)
	if err != nil {
		return nil, fmt.Errorf("ClickHouse plates: %w", err)
	}
	defer rows.Close()
	distances := map[string]int{}
	for rows.Next() {
		var text string
		var distance uint8
		if err := rows.Scan(&text, &distance); err != nil {
			return nil, fmt.Errorf("ClickHouse plates: %w", err)
		}
		distances[text] = int(distance)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("ClickHouse plates: %w", err)
	}
	if len(distances) > maxPlates {
		return nil, fmt.Errorf("%w: more than %d plates match, name more characters", search.ErrInvalid, maxPlates)
	}
	return distances, nil
}

func distanceTo(match search.PlateMatch) string {
	if match == search.Similar {
		return `damerauLevenshteinDistance(plate, @text)`
	}
	return `0`
}

// The driver cuts a plain time.Time to whole seconds.
func milliseconds(name string, t time.Time) driver.NamedDateValue {
	return clickhouse.DateNamed(name, t.UTC(), clickhouse.MilliSeconds)
}
