package clickhouse

import (
	"context"
	"fmt"
	"iter"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"

	"github.com/lecorrr/cctv-platform/internal/detection"
)

// CountByDay returns how many different detections each day has, by the start of the day in UTC. A day is a partition.
func (s *Store) CountByDay(ctx context.Context) (map[time.Time]uint64, error) {
	rows, err := s.conn.Query(ctx, `SELECT toStartOfDay(seen_at) AS day, count() FROM detections FINAL GROUP BY day
		SETTINGS do_not_merge_across_partitions_select_final = 1`)
	if err != nil {
		return nil, fmt.Errorf("count the days in ClickHouse: %w", err)
	}
	defer rows.Close()
	counts := map[time.Time]uint64{}
	for rows.Next() {
		var day time.Time
		var count uint64
		if err := rows.Scan(&day, &count); err != nil {
			return nil, fmt.Errorf("count the days in ClickHouse: %w", err)
		}
		counts[day.UTC()] = count
	}
	return counts, rows.Err()
}

// Day returns the detections of one day in the order of their ids. The ids are compared as text, because ClickHouse
// itself sorts UUIDs by their second half.
func (s *Store) Day(ctx context.Context, day time.Time) iter.Seq2[detection.Detection, error] {
	return func(yield func(detection.Detection, error) bool) {
		rows, err := s.conn.Query(ctx, `SELECT `+resultColumns+` FROM detections FINAL WHERE toYYYYMMDD(seen_at) = @day ORDER BY toString(id)`,
			clickhouse.Named("day", day.Year()*10000+int(day.Month())*100+day.Day()))
		if err != nil {
			yield(detection.Detection{}, fmt.Errorf("read a day from ClickHouse: %w", err))
			return
		}
		defer rows.Close()
		for rows.Next() {
			d, err := scan(rows)
			if err != nil {
				yield(detection.Detection{}, fmt.Errorf("read a day from ClickHouse: %w", err))
				return
			}
			if !yield(d, nil) {
				return
			}
		}
		if err := rows.Err(); err != nil {
			yield(detection.Detection{}, fmt.Errorf("read a day from ClickHouse: %w", err))
		}
	}
}
