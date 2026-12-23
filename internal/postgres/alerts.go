package postgres

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/lecorrr/cctv-platform/internal/alert"
	"github.com/lecorrr/cctv-platform/internal/audit"
)

const selectAlert = `
	SELECT a.id, a.version, a.status, w.priority, a.lookalike, w.id, w.plate, a.plate_read, w.reason, c.id, c.name, a.sightings,
	       a.first_seen_at, a.last_seen_at, ack.login, a.acknowledged_at, cl.login, a.closed_at, a.outcome, a.note,
	       v.state, v.starts_at, v.ends_at, v.file, v.size_bytes, v.sha256
	FROM alerts a
	JOIN watch_entries w ON w.id = a.watch_entry_id
	JOIN cameras c ON c.id = a.camera_id
	LEFT JOIN users ack ON ack.id = a.acknowledged_by
	LEFT JOIN users cl ON cl.id = a.closed_by
	LEFT JOIN alert_videos v ON v.alert_id = a.id
	WHERE a.camera_id IN (` + visibleCameras + `)`

type AlertFilter struct {
	// Empty for all.
	Status alert.Status
	// Alerts before this one, uuid.Nil for the newest.
	Before uuid.UUID
	Limit  int
}

func (s *Store) Alerts(ctx context.Context, userID uuid.UUID, f AlertFilter) ([]alert.Alert, error) {
	q := newQuery(selectAlert, userID)
	if f.Status != "" {
		q.and(`a.status = ?`, f.Status)
	}
	if f.Before != uuid.Nil {
		q.and(`a.id < ?`, f.Before)
	}
	q.add(` ORDER BY a.id DESC LIMIT ?`, f.Limit)
	rows, err := s.pool.Query(ctx, q.sql, q.args...)
	if err != nil {
		return nil, fmt.Errorf("read alerts: %w", err)
	}
	alerts, err := pgx.CollectRows(rows, pgx.RowToStructByPos[alert.Alert])
	if err != nil {
		return nil, fmt.Errorf("read alerts: %w", err)
	}
	return alerts, nil
}

// Alert returns ErrNotFound also for an alert from a camera that the user may not see.
func (s *Store) Alert(ctx context.Context, userID, id uuid.UUID) (alert.Alert, error) {
	return readAlert(ctx, s.pool, userID, id)
}

type querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

func readAlert(ctx context.Context, db querier, userID, id uuid.UUID) (alert.Alert, error) {
	rows, err := db.Query(ctx, selectAlert+` AND a.id = $2`, userID, id)
	if err != nil {
		return alert.Alert{}, fmt.Errorf("read alert: %w", err)
	}
	a, err := pgx.CollectExactlyOneRow(rows, pgx.RowToStructByPos[alert.Alert])
	if errors.Is(err, pgx.ErrNoRows) {
		return alert.Alert{}, fmt.Errorf("%w: no alert %s", ErrNotFound, id)
	}
	if err != nil {
		return alert.Alert{}, fmt.Errorf("read alert: %w", err)
	}
	return a, nil
}

// AcknowledgeAlert gives a new alert to the user. Of two users who try, the first one gets it.
func (s *Store) AcknowledgeAlert(ctx context.Context, user User, remoteIP string, id uuid.UUID) (alert.Alert, error) {
	return s.changeAlert(ctx, user, id, audit.Entry{Action: audit.AlertAcknowledged, RemoteIP: remoteIP}, `
		UPDATE alerts SET version = version + 1, status = 'acknowledged', acknowledged_by = $2, acknowledged_at = now()
		WHERE id = $1 AND status = 'new'`, id, user.ID)
}

func (s *Store) CloseAlert(ctx context.Context, user User, remoteIP string, id uuid.UUID, outcome alert.Outcome, note string) (alert.Alert, error) {
	return s.changeAlert(ctx, user, id, audit.Entry{Action: audit.AlertClosed, RemoteIP: remoteIP, Details: audit.Details("outcome", outcome)}, `
		UPDATE alerts SET version = version + 1, status = 'closed', closed_by = $2, closed_at = now(), outcome = $3, note = $4
		WHERE id = $1 AND status <> 'closed'`, id, user.ID, outcome, note)
}

func (s *Store) changeAlert(ctx context.Context, user User, id uuid.UUID, record audit.Entry, update string, args ...any) (alert.Alert, error) {
	var changed alert.Alert
	err := s.inTx(ctx, func(tx pgx.Tx) error {
		before, err := readAlert(ctx, tx, user.ID, id)
		if err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, update, args...)
		if err != nil {
			return fmt.Errorf("change alert: %w", err)
		}
		if tag.RowsAffected() == 0 {
			return fmt.Errorf("%w: the alert is already %s", ErrConflict, before.Status)
		}
		if changed, err = readAlert(ctx, tx, user.ID, id); err != nil {
			return err
		}
		if err := addToOutbox(ctx, tx, changed); err != nil {
			return err
		}
		record.Actor, record.Object = user.Login, id.String()
		return appendAudit(ctx, tx, record)
	})
	return changed, err
}

// RecordSighting adds a sighting to the open alert of the same visit or raises a new alert. It returns
// false when there was nothing to do: the sighting is already counted, or the plate is no longer watched. It
// returns ErrRefused when the sighting itself is wrong, such as one from a camera that no longer exists.
func (s *Store) RecordSighting(ctx context.Context, sg alert.Sighting) (bool, error) {
	changed := false
	err := s.inTx(ctx, func(tx pgx.Tx) error {
		a := alert.Alert{WatchEntryID: sg.WatchEntryID, CameraID: sg.CameraID}
		// 0 for an alert that the centre has to hear of, nil for another one.
		var centreVersion *int
		// The lock makes sightings of one plate wait for each other, so two of them cannot both raise an alert.
		err := tx.QueryRow(ctx, `
			SELECT plate, priority, CASE WHEN centre_user IS NOT NULL THEN 0 END
			FROM watch_entries WHERE id = $1 AND removed_at IS NULL FOR NO KEY UPDATE`, sg.WatchEntryID).
			Scan(&a.PlateWatched, &a.Priority, &centreVersion)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("lock watch entry: %w", err)
		}
		var counted bool
		err = tx.QueryRow(ctx, `SELECT EXISTS (SELECT FROM alert_sightings WHERE watch_entry_id = $1 AND detection_id = $2)`,
			sg.WatchEntryID, sg.DetectionID).Scan(&counted)
		if err != nil {
			return fmt.Errorf("look for the sighting: %w", err)
		}
		if counted {
			return nil
		}
		// An exact read says more than a look-alike, so it replaces one.
		err = tx.QueryRow(ctx, `
			UPDATE alerts SET
				version       = version + 1,
				sightings     = sightings + 1,
				first_seen_at = least(first_seen_at, $3),
				last_seen_at  = greatest(last_seen_at, $3),
				plate_read    = CASE WHEN lookalike AND NOT $5 THEN $4 ELSE plate_read END,
				lookalike     = lookalike AND $5
			WHERE id = (
				SELECT id FROM alerts
				WHERE watch_entry_id = $1 AND camera_id = $2 AND status <> 'closed'
				  AND last_seen_at >= $3::timestamptz - $6::interval AND first_seen_at <= $3::timestamptz + $6::interval
				ORDER BY last_seen_at DESC LIMIT 1)
			RETURNING id, version, status, plate_read, lookalike, sightings, first_seen_at, last_seen_at`,
			sg.WatchEntryID, sg.CameraID, sg.SeenAt, sg.PlateRead, sg.Lookalike, alert.SameVisit).
			Scan(&a.ID, &a.Version, &a.Status, &a.PlateRead, &a.Lookalike, &a.Sightings, &a.FirstSeenAt, &a.LastSeenAt)
		if errors.Is(err, pgx.ErrNoRows) {
			err = tx.QueryRow(ctx, `
				INSERT INTO alerts (watch_entry_id, camera_id, plate_read, lookalike, first_seen_at, last_seen_at, centre_version)
				VALUES ($1, $2, $4, $5, $3, $3, $6)
				RETURNING id, version, status, plate_read, lookalike, sightings, first_seen_at, last_seen_at`,
				sg.WatchEntryID, sg.CameraID, sg.SeenAt, sg.PlateRead, sg.Lookalike, centreVersion).
				Scan(&a.ID, &a.Version, &a.Status, &a.PlateRead, &a.Lookalike, &a.Sightings, &a.FirstSeenAt, &a.LastSeenAt)
		}
		if err != nil {
			return fmt.Errorf("write alert: %w", err)
		}
		_, err = tx.Exec(ctx, `INSERT INTO alert_sightings (watch_entry_id, detection_id, alert_id, seen_at) VALUES ($1, $2, $3, $4)`,
			sg.WatchEntryID, sg.DetectionID, a.ID, sg.SeenAt)
		if err != nil {
			return fmt.Errorf("write sighting: %w", err)
		}
		changed = true
		return addToOutbox(ctx, tx, a)
	})
	return changed && err == nil, markRefused(err)
}
