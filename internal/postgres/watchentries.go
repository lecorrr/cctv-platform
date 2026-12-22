package postgres

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/lecorrr/cctv-platform/internal/alert"
	"github.com/lecorrr/cctv-platform/internal/audit"
	"github.com/lecorrr/cctv-platform/internal/watchlist"
)

type WatchEntry struct {
	ID        uuid.UUID
	Plate     string
	Reason    string
	Priority  alert.Priority
	Active    bool
	ExpiresAt *time.Time
	CreatedBy string
	CreatedAt time.Time
	RemovedBy *string
	RemovedAt *time.Time
}

const inForce = `(w.removed_at IS NULL AND (w.expires_at IS NULL OR w.expires_at > now()))`

const selectWatchEntry = `
	SELECT w.id, w.plate, w.reason, w.priority, ` + inForce + `, w.expires_at, c.login, w.created_at, r.login, w.removed_at
	FROM watch_entries w JOIN users c ON c.id = w.created_by LEFT JOIN users r ON r.id = w.removed_by`

// WatchedPlates returns the entries in force, for matching.
func (s *Store) WatchedPlates(ctx context.Context) ([]watchlist.Entry, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT w.id, w.plate, coalesce(w.expires_at, '0001-01-01 00:00:00Z') FROM watch_entries w WHERE `+inForce)
	if err != nil {
		return nil, fmt.Errorf("read the watchlist: %w", err)
	}
	entries, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (watchlist.Entry, error) {
		var e watchlist.Entry
		err := row.Scan(&e.ID, &e.Plate, &e.ExpiresAt)
		e.ExpiresAt = e.ExpiresAt.UTC()
		return e, err
	})
	if err != nil {
		return nil, fmt.Errorf("read the watchlist: %w", err)
	}
	return entries, nil
}

type WatchEntryFilter struct {
	// Nil for all.
	Active *bool
	// Entries before this one, uuid.Nil for the newest.
	Before uuid.UUID
	Limit  int
}

func (s *Store) WatchEntries(ctx context.Context, f WatchEntryFilter) ([]WatchEntry, error) {
	q := newQuery(selectWatchEntry + ` WHERE true`)
	if f.Active != nil {
		q.and(inForce+` = ?`, *f.Active)
	}
	if f.Before != uuid.Nil {
		q.and(`w.id < ?`, f.Before)
	}
	q.add(` ORDER BY w.id DESC LIMIT ?`, f.Limit)
	rows, err := s.pool.Query(ctx, q.sql, q.args...)
	if err != nil {
		return nil, fmt.Errorf("read watch entries: %w", err)
	}
	entries, err := pgx.CollectRows(rows, pgx.RowToStructByPos[WatchEntry])
	if err != nil {
		return nil, fmt.Errorf("read watch entries: %w", err)
	}
	return entries, nil
}

type NewWatchEntry struct {
	Plate     string
	Reason    string
	Priority  alert.Priority
	ExpiresAt *time.Time
}

func (s *Store) AddWatchEntry(ctx context.Context, user User, remoteIP string, n NewWatchEntry) (WatchEntry, error) {
	var entry WatchEntry
	err := s.inTx(ctx, func(tx pgx.Tx) error {
		// An expired entry still holds the plate, since an index cannot depend on the time.
		if _, err := tx.Exec(ctx, `
			UPDATE watch_entries SET removed_at = now(), removed_by = $2
			WHERE plate = $1 AND removed_at IS NULL AND expires_at <= now()`, n.Plate, user.ID); err != nil {
			return fmt.Errorf("retire the expired entry: %w", err)
		}
		var id uuid.UUID
		err := tx.QueryRow(ctx, `
			INSERT INTO watch_entries (plate, reason, priority, expires_at, created_by) VALUES ($1, $2, $3, $4, $5) RETURNING id`,
			n.Plate, n.Reason, n.Priority, n.ExpiresAt, user.ID).Scan(&id)
		if violates(err, "watch_entries_one_per_plate") {
			return fmt.Errorf("%w: %s is already watched", ErrConflict, n.Plate)
		}
		if err != nil {
			return fmt.Errorf("add watch entry: %w", err)
		}
		rows, err := tx.Query(ctx, selectWatchEntry+` WHERE w.id = $1`, id)
		if err != nil {
			return fmt.Errorf("read watch entry: %w", err)
		}
		entry, err = pgx.CollectExactlyOneRow(rows, pgx.RowToStructByPos[WatchEntry])
		if err != nil {
			return fmt.Errorf("read watch entry: %w", err)
		}
		return appendAudit(ctx, tx, audit.Entry{Actor: user.Login, Action: audit.WatchEntryAdded, Object: id.String(),
			Reason: n.Reason, Details: audit.Details("plate", n.Plate, "priority", n.Priority), RemoteIP: remoteIP})
	})
	return entry, err
}

func (s *Store) RemoveWatchEntry(ctx context.Context, user User, remoteIP string, id uuid.UUID) error {
	return s.inTx(ctx, func(tx pgx.Tx) error {
		var plate string
		err := tx.QueryRow(ctx, `
			UPDATE watch_entries SET removed_at = now(), removed_by = $2 WHERE id = $1 AND removed_at IS NULL RETURNING plate`,
			id, user.ID).Scan(&plate)
		if errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("%w: no watch entry %s in force", ErrNotFound, id)
		}
		if err != nil {
			return fmt.Errorf("remove watch entry: %w", err)
		}
		return appendAudit(ctx, tx, audit.Entry{Actor: user.Login, Action: audit.WatchEntryRemoved, Object: id.String(),
			Details: audit.Details("plate", plate), RemoteIP: remoteIP})
	})
}
