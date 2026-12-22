package postgres

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/lecorrr/cctv-platform/internal/audit"
)

// One lock for the whole chain: the next record needs the hash of the last one.
const auditLock = 7_301_001

// RecordAudit writes a record on its own, for actions that change nothing, such as a search.
func (s *Store) RecordAudit(ctx context.Context, e audit.Entry) error {
	return s.inTx(ctx, func(tx pgx.Tx) error { return appendAudit(ctx, tx, e) })
}

// appendAudit goes last in a transaction, because it holds the chain's lock until the commit.
func appendAudit(ctx context.Context, tx pgx.Tx, e audit.Entry) error {
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, auditLock); err != nil {
		return fmt.Errorf("lock the audit log: %w", err)
	}
	var seq int64
	var hash []byte
	err := tx.QueryRow(ctx, `SELECT seq, hash FROM audit_records ORDER BY seq DESC LIMIT 1`).Scan(&seq, &hash)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("read the last audit record: %w", err)
	}
	r := audit.Append(seq, hash, time.Now(), e)
	if r.PrevHash == nil {
		r.PrevHash = []byte{}
	}
	_, err = tx.Exec(ctx, `
		INSERT INTO audit_records (seq, at, actor, action, object, reason, details, remote_ip, prev_hash, hash)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)`,
		r.Seq, r.At, r.Actor, r.Action, r.Object, r.Reason, r.Details, r.RemoteIP, r.PrevHash, r.Hash)
	if err != nil {
		return fmt.Errorf("write audit record: %w", err)
	}
	return nil
}

const auditColumns = `seq, at, actor, action, object, reason, details, remote_ip, prev_hash, hash`

func scanAudit(row pgx.CollectableRow) (audit.Record, error) {
	var r audit.Record
	err := row.Scan(&r.Seq, &r.At, &r.Actor, &r.Action, &r.Object, &r.Reason, &r.Details, &r.RemoteIP, &r.PrevHash, &r.Hash)
	return r, err
}

type AuditFilter struct {
	Actor  string
	Action string
	// Records before this number, 0 for the newest.
	Before int64
	Limit  int
}

func (s *Store) AuditRecords(ctx context.Context, f AuditFilter) ([]audit.Record, error) {
	q := newQuery(`SELECT ` + auditColumns + ` FROM audit_records WHERE true`)
	if f.Actor != "" {
		q.and(`actor = ?`, f.Actor)
	}
	if f.Action != "" {
		q.and(`action = ?`, f.Action)
	}
	if f.Before > 0 {
		q.and(`seq < ?`, f.Before)
	}
	q.add(` ORDER BY seq DESC LIMIT ?`, f.Limit)
	rows, err := s.pool.Query(ctx, q.sql, q.args...)
	if err != nil {
		return nil, fmt.Errorf("read audit records: %w", err)
	}
	records, err := pgx.CollectRows(rows, scanAudit)
	if err != nil {
		return nil, fmt.Errorf("read audit records: %w", err)
	}
	return records, nil
}

// AuditHead returns the number and hash of the last record, 0 and nil when there is none.
func (s *Store) AuditHead(ctx context.Context) (int64, []byte, error) {
	var seq int64
	var hash []byte
	err := s.pool.QueryRow(ctx, `SELECT seq, hash FROM audit_records ORDER BY seq DESC LIMIT 1`).Scan(&seq, &hash)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return 0, nil, fmt.Errorf("read the last audit record: %w", err)
	}
	return seq, hash, nil
}

// EachAuditRecord passes every record to check, from the first one, until check returns an error.
func (s *Store) EachAuditRecord(ctx context.Context, check func(audit.Record) error) error {
	return pgx.BeginTxFunc(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		// The log grows for years, so the usual limit on one statement does not fit.
		if _, err := tx.Exec(ctx, `SET LOCAL statement_timeout = '10min'`); err != nil {
			return fmt.Errorf("read audit records: %w", err)
		}
		rows, err := tx.Query(ctx, `SELECT `+auditColumns+` FROM audit_records ORDER BY seq`)
		if err != nil {
			return fmt.Errorf("read audit records: %w", err)
		}
		defer rows.Close()
		for rows.Next() {
			r, err := scanAudit(rows)
			if err != nil {
				return fmt.Errorf("read audit record: %w", err)
			}
			if err := check(r); err != nil {
				return err
			}
		}
		return rows.Err()
	})
}
