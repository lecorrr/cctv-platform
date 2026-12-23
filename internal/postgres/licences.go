package postgres

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/lecorrr/cctv-platform/internal/audit"
	"github.com/lecorrr/cctv-platform/internal/licence"
)

// EnsureInstallation gives the installation its id, once.
func (s *Store) EnsureInstallation(ctx context.Context, actor string) error {
	return s.inTx(ctx, func(tx pgx.Tx) error {
		var id uuid.UUID
		err := tx.QueryRow(ctx, `INSERT INTO installation DEFAULT VALUES ON CONFLICT (singleton) DO NOTHING RETURNING id`).Scan(&id)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("create the installation's id: %w", err)
		}
		return appendAudit(ctx, tx, audit.Entry{Actor: actor, Action: audit.InstallationMade, Object: id.String()})
	})
}

// LicenceRecord reads what the installation has to show. The times come from the audit log, which cannot be changed
// without breaking its chain.
func (s *Store) LicenceRecord(ctx context.Context) (licence.Record, licence.Usage, error) {
	var r licence.Record
	var usage licence.Usage
	err := pgx.BeginTxFunc(ctx, s.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `SELECT id FROM installation`).Scan(&r.Installation); err != nil {
			return fmt.Errorf("read the installation's id: %w", err)
		}
		// Of several the oldest counts, so that a new id does not bring a new trial.
		var since int64
		err := tx.QueryRow(ctx, `SELECT seq, at FROM audit_records WHERE action = $1 ORDER BY seq LIMIT 1`, audit.InstallationMade).
			Scan(&since, &r.SetUpAt)
		if err != nil {
			return fmt.Errorf("read when the platform was set up: %w", err)
		}
		var id uuid.UUID
		err = tx.QueryRow(ctx, `SELECT id, text FROM licences ORDER BY installed_at DESC, id DESC LIMIT 1`).Scan(&id, &r.Text)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("read the licence: %w", err)
		}
		if err == nil {
			// Its first installation, so that installing it again does not make the log forget a later time.
			err = tx.QueryRow(ctx, `SELECT seq FROM audit_records WHERE action = $1 AND object = $2 ORDER BY seq LIMIT 1`,
				audit.LicenceInstalled, id.String()).Scan(&since)
			if err != nil && !errors.Is(err, pgx.ErrNoRows) {
				return fmt.Errorf("read when the licence was installed: %w", err)
			}
		}
		if err := tx.QueryRow(ctx, `SELECT max(at) FROM audit_records WHERE seq >= $1`, since).Scan(&r.LatestAt); err != nil {
			return fmt.Errorf("read the latest time in the audit log: %w", err)
		}
		usage, err = readUsage(ctx, tx)
		return err
	})
	return r, usage, err
}

func readUsage(ctx context.Context, tx pgx.Tx) (licence.Usage, error) {
	var u licence.Usage
	err := tx.QueryRow(ctx, `
		SELECT count(*), count(s.camera_id),
		       EXISTS (SELECT singleton FROM centre) OR EXISTS (SELECT singleton FROM uplink)
		FROM cameras c JOIN devices d ON d.id = c.device_id LEFT JOIN camera_streams s ON s.camera_id = c.id
		WHERE d.revoked_at IS NULL`).Scan(&u.Cameras, &u.WithVideo, &u.Exchange)
	if err != nil {
		return u, fmt.Errorf("read what is in use: %w", err)
	}
	return u, nil
}

// InstallLicence makes a licence the one that counts. The caller has checked its signature.
func (s *Store) InstallLicence(ctx context.Context, actor string, terms licence.Terms, text string) error {
	return s.inTx(ctx, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
			INSERT INTO licences (id, text) VALUES ($1, $2) ON CONFLICT (id) DO UPDATE SET text = excluded.text, installed_at = now()`,
			terms.ID, text)
		if err != nil {
			return fmt.Errorf("install the licence: %w", err)
		}
		err = appendAudit(ctx, tx, audit.Entry{Actor: actor, Action: audit.LicenceInstalled, Object: terms.ID.String(), Details: audit.Details(
			"customer", terms.Customer, "issued", terms.Issued, "until", terms.Until, "cameras", terms.Cameras, "features", terms.Features)})
		if err != nil {
			return err
		}
		// After the audit record, as in checkCameraLimit.
		usage, err := readUsage(ctx, tx)
		if err != nil {
			return err
		}
		return terms.Fits(usage)
	})
}
