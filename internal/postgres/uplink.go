package postgres

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/lecorrr/cctv-platform/internal/audit"
	"github.com/lecorrr/cctv-platform/internal/exchange"
)

// Uplink is the connection of this site to its centre.
type Uplink struct {
	SiteID   uuid.UUID
	SiteName string
	// HOST:PORT of the centre.
	Address     string
	Authority   []byte
	Certificate []byte
	// Sealed.
	PrivateKey []byte
	// Whether the centre may search here.
	Searches bool
	JoinedAt time.Time
	// When the centre last answered, nil for never, and what is wrong since then.
	ContactedAt *time.Time
	Problem     string

	// The record of the centre's audit log for the newest change of its watchlist that is here. Empty before the first.
	List audit.Head
	// The alert that the centre confirmed last. Nil before the first.
	Confirmed *exchange.AlertVersion
}

// RequestUplink keeps the key of a request until its answer comes. An older request without an answer is forgotten.
func (s *Store) RequestUplink(ctx context.Context, privateKey []byte) error {
	_, err := s.pool.Exec(ctx, `
		INSERT INTO uplink_request (private_key) VALUES ($1)
		ON CONFLICT (singleton) DO UPDATE SET private_key = excluded.private_key, created_at = now()`, privateKey)
	if err != nil {
		return fmt.Errorf("store the request to a centre: %w", err)
	}
	return nil
}

// RequestedKey returns the sealed key of the request that waits for its answer.
func (s *Store) RequestedKey(ctx context.Context) ([]byte, error) {
	var key []byte
	err := s.pool.QueryRow(ctx, `SELECT private_key FROM uplink_request`).Scan(&key)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, fmt.Errorf("%w: this site has not asked for a certificate, or its request was answered", ErrNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("read the request to a centre: %w", err)
	}
	return key, nil
}

func (s *Store) JoinCentre(ctx context.Context, actor string, u Uplink) error {
	return s.inTx(ctx, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
			INSERT INTO uplink (site_id, site_name, address, authority, certificate, private_key) VALUES ($1, $2, $3, $4, $5, $6)`,
			u.SiteID, u.SiteName, u.Address, u.Authority, u.Certificate, u.PrivateKey)
		if violates(err, "uplink_pkey") {
			return fmt.Errorf("%w: this site belongs to a centre, leave that one first", ErrConflict)
		}
		if err != nil {
			return fmt.Errorf("join the centre: %w", err)
		}
		if _, err := tx.Exec(ctx, `DELETE FROM uplink_request`); err != nil {
			return fmt.Errorf("forget the request: %w", err)
		}
		return appendAudit(ctx, tx, audit.Entry{Actor: actor, Action: audit.CentreJoined, Object: u.Address, Details: audit.Details("site", u.SiteName)})
	})
}

// LeaveCentre ends the connection. The plates of the centre are no longer looked for; the alerts on them stay.
func (s *Store) LeaveCentre(ctx context.Context, actor string) error {
	return s.inTx(ctx, func(tx pgx.Tx) error {
		var address string
		err := tx.QueryRow(ctx, `DELETE FROM uplink RETURNING address`).Scan(&address)
		if errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("%w: this site belongs to no centre", ErrNotFound)
		}
		if err != nil {
			return fmt.Errorf("leave the centre: %w", err)
		}
		if _, err := tx.Exec(ctx, `UPDATE watch_entries SET removed_at = now() WHERE centre_user IS NOT NULL AND removed_at IS NULL`); err != nil {
			return fmt.Errorf("remove the plates of the centre: %w", err)
		}
		if _, err := tx.Exec(ctx, `UPDATE alerts SET centre_version = NULL WHERE centre_version IS NOT NULL`); err != nil {
			return fmt.Errorf("forget what the centre has confirmed: %w", err)
		}
		return appendAudit(ctx, tx, audit.Entry{Actor: actor, Action: audit.CentreLeft, Object: address})
	})
}

// AllowCentreSearches is the site's own decision.
func (s *Store) AllowCentreSearches(ctx context.Context, actor string, allowed bool) error {
	return s.inTx(ctx, func(tx pgx.Tx) error {
		var address string
		err := tx.QueryRow(ctx, `UPDATE uplink SET searches = $1 RETURNING address`, allowed).Scan(&address)
		if errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("%w: this site belongs to no centre", ErrNotFound)
		}
		if err != nil {
			return fmt.Errorf("change what the centre may do: %w", err)
		}
		return appendAudit(ctx, tx, audit.Entry{Actor: actor, Action: audit.CentreSearches, Object: address, Details: audit.Details("allowed", allowed)})
	})
}

// Uplink returns ErrNotFound when this site belongs to no centre.
func (s *Store) Uplink(ctx context.Context) (Uplink, error) {
	var u Uplink
	var confirmed *uuid.UUID
	var version *int
	err := s.pool.QueryRow(ctx, `
		SELECT site_id, site_name, address, authority, certificate, private_key, searches, joined_at, contacted_at, problem,
		       coalesce(list_seq, 0), list_hash, confirmed_alert_id, confirmed_version
		FROM uplink`).Scan(&u.SiteID, &u.SiteName, &u.Address, &u.Authority, &u.Certificate, &u.PrivateKey, &u.Searches, &u.JoinedAt,
		&u.ContactedAt, &u.Problem, &u.List.Seq, &u.List.Hash, &confirmed, &version)
	if errors.Is(err, pgx.ErrNoRows) {
		return u, fmt.Errorf("%w: this site belongs to no centre", ErrNotFound)
	}
	if err != nil {
		return u, fmt.Errorf("read the connection to the centre: %w", err)
	}
	if confirmed != nil {
		u.Confirmed = &exchange.AlertVersion{ID: *confirmed, Version: *version}
	}
	return u, nil
}

// NoteContact keeps for the administrator whether the centre has answered. The problem is empty when it did.
func (s *Store) NoteContact(ctx context.Context, problem string) error {
	_, err := s.pool.Exec(ctx, `UPDATE uplink SET problem = $1, contacted_at = CASE WHEN $1 = '' THEN now() ELSE contacted_at END`, problem)
	if err != nil {
		return fmt.Errorf("note the contact with the centre: %w", err)
	}
	return nil
}

// RenewCertificate replaces the certificate of the same key.
func (s *Store) RenewCertificate(ctx context.Context, siteID uuid.UUID, certificate []byte) error {
	if _, err := s.pool.Exec(ctx, `UPDATE uplink SET certificate = $2 WHERE site_id = $1`, siteID, certificate); err != nil {
		return fmt.Errorf("store the new certificate: %w", err)
	}
	return nil
}

// AlertsForCentre returns alerts whose newest state the centre has not confirmed. However long the centre is away, each
// alert waits once.
func (s *Store) AlertsForCentre(ctx context.Context, limit int) ([]exchange.Alert, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT a.id, a.version, a.watch_entry_id, a.camera_id, c.name, a.plate_read, a.lookalike, a.status, a.sightings, a.first_seen_at,
		       a.last_seen_at, coalesce(cl.login, ack.login), coalesce(a.closed_at, a.acknowledged_at), a.outcome, a.note
		FROM alerts a
		JOIN cameras c ON c.id = a.camera_id
		LEFT JOIN users ack ON ack.id = a.acknowledged_by
		LEFT JOIN users cl ON cl.id = a.closed_by
		WHERE a.version > a.centre_version ORDER BY a.id LIMIT $1`, limit)
	if err != nil {
		return nil, fmt.Errorf("read the alerts for the centre: %w", err)
	}
	alerts, err := pgx.CollectRows(rows, pgx.RowToStructByPos[exchange.Alert])
	if err != nil {
		return nil, fmt.Errorf("read the alerts for the centre: %w", err)
	}
	return alerts, nil
}

func (s *Store) CountAlertsForCentre(ctx context.Context) (int, error) {
	var count int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM alerts WHERE version > centre_version`).Scan(&count); err != nil {
		return 0, fmt.Errorf("count the alerts for the centre: %w", err)
	}
	return count, nil
}

// ConfirmAlerts notes which states the centre has. An alert that has changed meanwhile goes on waiting. The last one is
// remembered as the proof that the centre still has them, nil when it refused them all.
func (s *Store) ConfirmAlerts(ctx context.Context, confirmed []exchange.AlertVersion, last *exchange.AlertVersion) error {
	return s.inTx(ctx, func(tx pgx.Tx) error {
		for _, c := range confirmed {
			if _, err := tx.Exec(ctx, `UPDATE alerts SET centre_version = $2 WHERE id = $1 AND centre_version < $2`, c.ID, c.Version); err != nil {
				return fmt.Errorf("confirm an alert: %w", err)
			}
		}
		if last == nil {
			return nil
		}
		if _, err := tx.Exec(ctx, `UPDATE uplink SET confirmed_alert_id = $1, confirmed_version = $2`, last.ID, last.Version); err != nil {
			return fmt.Errorf("remember the last confirmed alert: %w", err)
		}
		return nil
	})
}

// SendAllAlertsAgain is for a centre that has lost some.
func (s *Store) SendAllAlertsAgain(ctx context.Context) error {
	return s.inTx(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE alerts SET centre_version = 0 WHERE centre_version > 0`); err != nil {
			return fmt.Errorf("send all alerts again: %w", err)
		}
		if _, err := tx.Exec(ctx, `UPDATE uplink SET confirmed_alert_id = NULL, confirmed_version = NULL`); err != nil {
			return fmt.Errorf("send all alerts again: %w", err)
		}
		return nil
	})
}

// ReceiveWatchlist takes over changes of the centre's watchlist, or with whole the complete list in place of what is
// here. Either way it happens at once, so there is no moment without the plates that stay. It returns how many entries
// the rules of this database do not allow; those are left out.
func (s *Store) ReceiveWatchlist(ctx context.Context, entries []exchange.Entry, whole bool, upTo audit.Head) (refused int, err error) {
	err = s.inTx(ctx, func(tx pgx.Tx) error {
		added, removed := []string{}, []string{}
		if whole {
			ids := make([]uuid.UUID, 0, len(entries))
			for _, e := range entries {
				if e.Watched != nil {
					ids = append(ids, e.ID)
				}
			}
			rows, err := tx.Query(ctx, `
				UPDATE watch_entries SET removed_at = now()
				WHERE centre_user IS NOT NULL AND removed_at IS NULL AND id <> ALL($1) RETURNING plate`, ids)
			if err != nil {
				return fmt.Errorf("remove the plates that the centre does not have: %w", err)
			}
			if removed, err = pgx.AppendRows(removed, rows, pgx.RowTo[string]); err != nil {
				return fmt.Errorf("remove the plates that the centre does not have: %w", err)
			}
		}
		for _, e := range entries {
			// In a transaction of its own inside this one, so that a refused entry does not take the others with it.
			var plate string
			err := markRefused(pgx.BeginFunc(ctx, tx, func(tx pgx.Tx) error {
				var err error
				plate, err = receiveEntry(ctx, tx, e)
				return err
			}))
			switch {
			case errors.Is(err, ErrRefused):
				refused++
			case err != nil:
				return err
			case plate == "": // nothing new
			case e.Watched == nil:
				removed = append(removed, plate)
			default:
				added = append(added, plate)
			}
		}
		if _, err := tx.Exec(ctx, `UPDATE uplink SET list_seq = nullif($1, 0), list_hash = $2`, upTo.Seq, upTo.Hash); err != nil {
			return fmt.Errorf("remember where the centre's watchlist was read: %w", err)
		}
		if len(added)+len(removed) == 0 {
			return nil
		}
		return appendAudit(ctx, tx, audit.Entry{Actor: "centre", Action: audit.WatchlistReceived, Details: audit.Details("added", added, "removed", removed)})
	})
	return refused, err
}

// receiveEntry returns the plate, or nothing when the entry is here already, or is not here and removed.
func receiveEntry(ctx context.Context, tx pgx.Tx, e exchange.Entry) (string, error) {
	var plate string
	var err error
	if w := e.Watched; w != nil {
		// An entry of this site is never touched, whatever its id.
		err = tx.QueryRow(ctx, `
			INSERT INTO watch_entries AS t (id, plate, reason, priority, expires_at, centre_user, created_at) VALUES ($1, $2, $3, $4, $5, $6, $7)
			ON CONFLICT (id) DO UPDATE SET removed_at = NULL WHERE t.centre_user IS NOT NULL AND t.removed_at IS NOT NULL
			RETURNING plate`, e.ID, w.Plate, w.Reason, w.Priority, w.ExpiresAt, w.AddedBy, w.AddedAt).Scan(&plate)
	} else {
		err = tx.QueryRow(ctx, `
			UPDATE watch_entries SET removed_at = now() WHERE id = $1 AND centre_user IS NOT NULL AND removed_at IS NULL RETURNING plate`, e.ID).
			Scan(&plate)
	}
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return "", fmt.Errorf("receive an entry of the centre: %w", err)
	}
	return plate, nil
}

// AuditRecordHash returns no hash for a record that does not exist.
func (s *Store) AuditRecordHash(ctx context.Context, seq int64) (audit.Head, error) {
	head := audit.Head{Seq: seq}
	err := s.pool.QueryRow(ctx, `SELECT hash FROM audit_records WHERE seq = $1`, seq).Scan(&head.Hash)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return head, fmt.Errorf("read an audit record: %w", err)
	}
	return head, nil
}
