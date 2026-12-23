package postgres

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// diagnoses say how PostgreSQL is doing, and nothing about what is in it.
var diagnoses = []struct{ name, sql string }{
	{"server", `SELECT version(), pg_postmaster_start_time() AS started, pg_size_pretty(pg_database_size(current_database())) AS size`},
	{"schema", `SELECT version_id, tstamp FROM goose_db_version ORDER BY id`},
	{"tables", `
		SELECT relname AS name, n_live_tup AS rows, n_dead_tup AS dead_rows, pg_size_pretty(pg_total_relation_size(relid)) AS size,
		       seq_scan, idx_scan, last_autovacuum, last_autoanalyze
		FROM pg_stat_user_tables ORDER BY pg_total_relation_size(relid) DESC`},
	{"unused indexes", `SELECT relname AS "table", indexrelname AS index, idx_scan FROM pg_stat_user_indexes WHERE idx_scan = 0 ORDER BY 1, 2`},
	{"connections", `
		SELECT application_name, state, wait_event_type, wait_event, count(*), max(now() - xact_start)::text AS longest_transaction
		FROM pg_stat_activity WHERE datname = current_database() GROUP BY 1, 2, 3, 4 ORDER BY 1, 2`},
	{"waiting for locks", `
		SELECT a.application_name, l.locktype, l.mode, c.relname, (now() - a.query_start)::text AS since
		FROM pg_locks l JOIN pg_stat_activity a USING (pid) LEFT JOIN pg_class c ON c.oid = l.relation WHERE NOT l.granted`},
	{"totals", `
		SELECT xact_commit, xact_rollback, deadlocks, temp_files, blks_read, blks_hit, stats_reset
		FROM pg_stat_database WHERE datname = current_database()`},
	{"outbox", `SELECT count(*), min(created_at) AS oldest FROM outbox`},
	{"alerts", `SELECT status, count(*), max(id::text) AS newest FROM alerts GROUP BY status`},
}

// Diagnose needs the owner's rights.
func (s *Store) Diagnose(ctx context.Context) (map[string]any, error) {
	found := map[string]any{}
	for _, d := range diagnoses {
		rows, err := s.pool.Query(ctx, d.sql)
		if err != nil {
			return found, fmt.Errorf("%s: %w", d.name, err)
		}
		if found[d.name], err = pgx.CollectRows(rows, pgx.RowToMap); err != nil {
			return found, fmt.Errorf("%s: %w", d.name, err)
		}
	}
	return found, nil
}
