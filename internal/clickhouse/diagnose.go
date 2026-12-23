package clickhouse

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/ClickHouse/clickhouse-go/v2"
)

// diagnoses return JSON. They say how ClickHouse is doing, and nothing about what is in it: no query is among them.
var diagnoses = []struct{ name, sql string }{
	{"server", `SELECT version() AS version, uptime() AS uptime_seconds`},
	{"tables", `
		SELECT table, sum(rows) AS rows, count() AS parts, formatReadableSize(sum(bytes_on_disk)) AS size, min(min_time) AS oldest
		FROM system.parts WHERE database = currentDatabase() AND active GROUP BY table ORDER BY table`},
	{"disks", `SELECT name, formatReadableSize(free_space) AS free, formatReadableSize(total_space) AS total FROM system.disks`},
	{"merges", `SELECT table, round(elapsed) AS seconds, round(progress, 2) AS progress, num_parts FROM system.merges`},
	{"mutations", `SELECT table, command, create_time, parts_to_do, latest_fail_reason FROM system.mutations WHERE NOT is_done`},
	{"errors", `SELECT name, value AS count, last_error_time FROM system.errors ORDER BY last_error_time DESC LIMIT 30`},
	{"queries of the last day", `
		SELECT toStartOfHour(event_time) AS hour, query_kind, count() AS queries, countIf(exception_code != 0) AS failed,
		       round(quantile(0.95)(query_duration_ms)) AS p95_ms, formatReadableSize(max(memory_usage)) AS most_memory
		FROM system.query_log WHERE type != 'QueryStart' AND event_time > now() - INTERVAL 1 DAY GROUP BY hour, query_kind ORDER BY hour, query_kind`},
}

func (s *Store) Diagnose(ctx context.Context) (map[string]any, error) {
	found := map[string]any{}
	for _, d := range diagnoses {
		rows, err := s.jsonRows(ctx, d.sql)
		var failed *clickhouse.Exception
		if errors.As(err, &failed) && failed.Code == unknownTable {
			continue // ClickHouse makes its journals when it writes to them for the first time
		}
		if err != nil {
			return found, fmt.Errorf("%s: %w", d.name, err)
		}
		found[d.name] = rows
	}
	return found, nil
}

const unknownTable = 60

func (s *Store) jsonRows(ctx context.Context, sql string) ([]json.RawMessage, error) {
	rows, err := s.conn.Query(ctx, `SELECT formatRowNoNewline('JSONEachRow', *) FROM (`+sql+`)`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	found := []json.RawMessage{}
	for rows.Next() {
		var row string
		if err := rows.Scan(&row); err != nil {
			return nil, err
		}
		found = append(found, json.RawMessage(row))
	}
	return found, rows.Err()
}
