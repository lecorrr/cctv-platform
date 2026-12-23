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
	"github.com/lecorrr/cctv-platform/internal/exchange"
)

// Centre is what makes this installation a centre.
type Centre struct {
	// HOST:PORT under which the sites reach it.
	Address     string
	Certificate []byte
	// Sealed.
	PrivateKey []byte
}

func (s *Store) MakeCentre(ctx context.Context, actor string, c Centre) error {
	return s.inTx(ctx, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO centre (address, certificate, private_key) VALUES ($1, $2, $3)`, c.Address, c.Certificate, c.PrivateKey)
		if violates(err, "centre_pkey") {
			return fmt.Errorf("%w: this installation is a centre already", ErrConflict)
		}
		if err != nil {
			return fmt.Errorf("make a centre: %w", err)
		}
		return appendAudit(ctx, tx, audit.Entry{Actor: actor, Action: audit.CentreMade, Object: c.Address})
	})
}

// Centre returns ErrNotFound when this installation is none.
func (s *Store) Centre(ctx context.Context) (Centre, error) {
	var c Centre
	err := s.pool.QueryRow(ctx, `SELECT address, certificate, private_key FROM centre`).Scan(&c.Address, &c.Certificate, &c.PrivateKey)
	if errors.Is(err, pgx.ErrNoRows) {
		return c, fmt.Errorf("%w: this installation is not a centre", ErrNotFound)
	}
	if err != nil {
		return c, fmt.Errorf("read the centre: %w", err)
	}
	return c, nil
}

// AddSite registers a site by its key. Its alerts belong to the camera group with its name, which is created if needed.
func (s *Store) AddSite(ctx context.Context, actor, name string, keyHash [32]byte) (uuid.UUID, error) {
	var id uuid.UUID
	err := s.inTx(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO camera_groups (name) VALUES ($1) ON CONFLICT DO NOTHING`, name); err != nil {
			return fmt.Errorf("add camera group: %w", err)
		}
		err := tx.QueryRow(ctx, `INSERT INTO sites (name, group_id, key_hash) SELECT $1, id, $2 FROM camera_groups WHERE name = $1 RETURNING id`,
			name, keyHash[:]).Scan(&id)
		switch {
		case violates(err, "sites_one_per_name"):
			return fmt.Errorf("%w: there is a site %s already", ErrConflict, name)
		case violates(err, "sites_unique_key"):
			return fmt.Errorf("%w: this request was used before, make a new one at the site", ErrConflict)
		case err != nil:
			return fmt.Errorf("add site: %w", err)
		}
		return appendAudit(ctx, tx, audit.Entry{Actor: actor, Action: audit.SiteAdded, Object: id.String(), Details: audit.Details("name", name)})
	})
	return id, err
}

// RemoveSite ends the connection of a site within seconds. Its alerts stay.
func (s *Store) RemoveSite(ctx context.Context, actor, name string) error {
	return s.changeSite(ctx, actor, name, audit.SiteRemoved, `UPDATE sites SET removed_at = now() WHERE name = $1 AND removed_at IS NULL RETURNING id`)
}

// AcceptSiteLog forgets what this centre remembers of the audit log of a site, and remembers what the site shows next.
func (s *Store) AcceptSiteLog(ctx context.Context, actor, name string) error {
	return s.changeSite(ctx, actor, name, audit.SiteLogAccepted, `
		UPDATE site_status SET audit_seq = 0, audit_hash = '', audit_confirmed_at = NULL, audit_problem = ''
		WHERE site_id = (SELECT id FROM sites WHERE name = $1 AND removed_at IS NULL) RETURNING site_id`)
}

func (s *Store) changeSite(ctx context.Context, actor, name string, action audit.Action, update string) error {
	return s.inTx(ctx, func(tx pgx.Tx) error {
		var id uuid.UUID
		err := tx.QueryRow(ctx, update, name).Scan(&id)
		if errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("%w: no site %s", ErrNotFound, name)
		}
		if err != nil {
			return fmt.Errorf("change site: %w", err)
		}
		return appendAudit(ctx, tx, audit.Entry{Actor: actor, Action: action, Object: id.String(), Details: audit.Details("name", name)})
	})
}

// Site is a site and what it last said about itself.
type Site struct {
	ID      uuid.UUID
	Name    string
	AddedAt time.Time

	// Nil until the site has called for the first time, and so is what follows.
	SeenAt           *time.Time
	Version          *string
	Cameras          *int
	CamerasRecorded  *int
	CamerasOffline   *int
	Licence          *string
	AlertsWaiting    *int
	CertificateUntil *time.Time
	// Its clock minus the one here.
	ClockAhead       *time.Duration
	AuditConfirmedAt *time.Time
	AuditProblem     *string
}

const siteSilence = 90 * time.Second

// Online tells whether the site has called lately. It does so twice a minute.
func (s Site) Online(now time.Time) bool { return s.SeenAt != nil && now.Sub(*s.SeenAt) < siteSilence }

const selectSite = `
	SELECT s.id, s.name, s.added_at, t.seen_at, t.version, t.cameras, t.cameras_recorded, t.cameras_offline, t.licence,
	       t.alerts_waiting, t.certificate_until, t.clock_ahead, t.audit_confirmed_at, t.audit_problem
	FROM sites s LEFT JOIN site_status t ON t.site_id = s.id
	WHERE s.removed_at IS NULL`

// Every read of a site by a user goes through this condition. $1 is the user.
const visibleSites = `SELECT s.id FROM sites s JOIN user_camera_groups g ON g.group_id = s.group_id WHERE g.user_id = $1`

// Sites returns all sites, for the administrator and for the centre itself.
func (s *Store) Sites(ctx context.Context) ([]Site, error) {
	return s.readSites(ctx, selectSite+` ORDER BY s.name`)
}

func (s *Store) VisibleSites(ctx context.Context, userID uuid.UUID) ([]Site, error) {
	return s.readSites(ctx, selectSite+` AND s.id IN (`+visibleSites+`) ORDER BY s.name`, userID)
}

func (s *Store) readSites(ctx context.Context, sql string, args ...any) ([]Site, error) {
	rows, err := s.pool.Query(ctx, sql, args...)
	if err != nil {
		return nil, fmt.Errorf("read sites: %w", err)
	}
	sites, err := pgx.CollectRows(rows, pgx.RowToStructByPos[Site])
	if err != nil {
		return nil, fmt.Errorf("read sites: %w", err)
	}
	return sites, nil
}

// SiteByKey returns ErrNotFound for a key of no site, and of one that was removed.
func (s *Store) SiteByKey(ctx context.Context, keyHash [32]byte) (id uuid.UUID, name string, err error) {
	err = s.pool.QueryRow(ctx, `SELECT id, name FROM sites WHERE key_hash = $1 AND removed_at IS NULL`, keyHash[:]).Scan(&id, &name)
	if errors.Is(err, pgx.ErrNoRows) {
		return id, "", fmt.Errorf("%w: no site has this key", ErrNotFound)
	}
	if err != nil {
		return id, "", fmt.Errorf("read the site of a key: %w", err)
	}
	return id, name, nil
}

// StoreSiteStatus also compares the audit log of the site with what is remembered of it. It returns the number of the
// record that the site has to show next time.
func (s *Store) StoreSiteStatus(ctx context.Context, siteID uuid.UUID, now time.Time, status exchange.Status) (int64, error) {
	var witness audit.Witness
	err := s.inTx(ctx, func(tx pgx.Tx) error {
		var before string
		err := tx.QueryRow(ctx, `SELECT audit_seq, audit_hash, audit_problem FROM site_status WHERE site_id = $1 FOR UPDATE`, siteID).
			Scan(&witness.Seen.Seq, &witness.Seen.Hash, &before)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("read what is known of the site: %w", err)
		}
		confirmed, problem := witness.Look(status.AuditNewest, status.AuditShown)
		var confirmedAt *time.Time
		if confirmed {
			confirmedAt = &now
		}
		if !confirmed && problem == "" {
			problem = before
		}
		_, err = tx.Exec(ctx, `
			INSERT INTO site_status AS t (site_id, seen_at, version, cameras, cameras_recorded, cameras_offline, licence, alerts_waiting,
				certificate_until, clock_ahead, audit_seq, audit_hash, audit_confirmed_at, audit_problem)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14)
			ON CONFLICT (site_id) DO UPDATE SET
				seen_at = excluded.seen_at, version = excluded.version, cameras = excluded.cameras,
				cameras_recorded = excluded.cameras_recorded, cameras_offline = excluded.cameras_offline,
				licence = excluded.licence, alerts_waiting = excluded.alerts_waiting,
				certificate_until = excluded.certificate_until, clock_ahead = excluded.clock_ahead,
				audit_seq = excluded.audit_seq, audit_hash = excluded.audit_hash, audit_problem = excluded.audit_problem,
				audit_confirmed_at = coalesce(excluded.audit_confirmed_at, t.audit_confirmed_at)`,
			siteID, now, status.Version, status.Cameras, status.CamerasRecorded, status.CamerasOffline, status.Licence,
			status.AlertsWaiting, status.CertificateUntil, status.SentAt.Sub(now), witness.Seen.Seq, orEmpty(witness.Seen.Hash), confirmedAt, problem)
		if err != nil {
			return fmt.Errorf("store the status of the site: %w", err)
		}
		if problem == "" || problem == before {
			return nil
		}
		return appendAudit(ctx, tx, audit.Entry{Actor: "centre", Action: audit.SiteLogBroken, Object: siteID.String(), Reason: problem})
	})
	return witness.Seen.Seq, markRefused(err)
}

func orEmpty(b []byte) []byte {
	if b == nil {
		return []byte{}
	}
	return b
}

// RefusedAlert is one that this centre will never take.
type RefusedAlert struct {
	ID      uuid.UUID
	Problem string
}

// StoreSiteAlerts keeps the newest version of each alert, whatever the order in which they come. It returns
// ErrStartOver when it does not know the one that the site believes to be here.
func (s *Store) StoreSiteAlerts(ctx context.Context, siteID uuid.UUID, alerts []exchange.Alert, last *exchange.AlertVersion) ([]RefusedAlert, error) {
	var refused []RefusedAlert
	err := s.inTx(ctx, func(tx pgx.Tx) error {
		if last != nil {
			var known bool
			err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT FROM site_alerts WHERE site_id = $1 AND alert_id = $2 AND version >= $3)`,
				siteID, last.ID, last.Version).Scan(&known)
			if err != nil {
				return fmt.Errorf("look for the last alert of the site: %w", err)
			}
			if !known {
				return exchange.ErrStartOver
			}
		}
		for _, a := range alerts {
			// In a transaction of its own inside this one, so that a refused alert does not take the others with it.
			err := markRefused(pgx.BeginFunc(ctx, tx, func(tx pgx.Tx) error { return storeSiteAlert(ctx, tx, siteID, a) }))
			if errors.Is(err, ErrRefused) {
				refused = append(refused, RefusedAlert{a.ID, err.Error()})
				continue
			}
			if err != nil {
				return err
			}
		}
		return nil
	})
	return refused, err
}

func storeSiteAlert(ctx context.Context, tx pgx.Tx, siteID uuid.UUID, a exchange.Alert) error {
	tag, err := tx.Exec(ctx, `
		INSERT INTO site_alerts AS t (site_id, alert_id, version, watch_entry_id, camera_id, camera_name, plate_read, lookalike, status,
			sightings, first_seen_at, last_seen_at, handled_by, handled_at, outcome, note)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16)
		ON CONFLICT (site_id, alert_id) DO UPDATE SET
			version = excluded.version, camera_name = excluded.camera_name, plate_read = excluded.plate_read, lookalike = excluded.lookalike,
			status = excluded.status, sightings = excluded.sightings, first_seen_at = excluded.first_seen_at,
			last_seen_at = excluded.last_seen_at, handled_by = excluded.handled_by, handled_at = excluded.handled_at,
			outcome = excluded.outcome, note = excluded.note, received_at = now()
		WHERE t.version < excluded.version`,
		siteID, a.ID, a.Version, a.WatchEntryID, a.CameraID, a.CameraName, a.PlateRead, a.Lookalike, a.Status,
		a.Sightings, a.FirstSeenAt, a.LastSeenAt, a.HandledBy, a.HandledAt, a.Outcome, a.Note)
	if err != nil {
		return fmt.Errorf("store an alert of a site: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return nil // this version, or a newer one, is here
	}
	return addSiteAlertToOutbox(ctx, tx, siteID, a)
}

// SiteAlert is an alert at a site as users of the centre see it.
type SiteAlert struct {
	exchange.Alert
	SiteID       uuid.UUID
	SiteName     string
	PlateWatched string
	Priority     alert.Priority
	Reason       string
	ReceivedAt   time.Time
}

const selectSiteAlert = `
	SELECT a.alert_id, a.version, a.watch_entry_id, a.camera_id, a.camera_name, a.plate_read, a.lookalike, a.status, a.sightings,
	       a.first_seen_at, a.last_seen_at, a.handled_by, a.handled_at, a.outcome, a.note,
	       a.site_id, n.name, w.plate, w.priority, w.reason, a.received_at
	FROM site_alerts a JOIN sites n ON n.id = a.site_id JOIN watch_entries w ON w.id = a.watch_entry_id
	WHERE a.site_id IN (` + visibleSites + `)`

type SiteAlertFilter struct {
	// uuid.Nil for all.
	Site uuid.UUID
	// Empty for all.
	Status alert.Status
	// Alerts before this one, uuid.Nil for the newest.
	Before uuid.UUID
	Limit  int
}

func (s *Store) SiteAlerts(ctx context.Context, userID uuid.UUID, f SiteAlertFilter) ([]SiteAlert, error) {
	q := newQuery(selectSiteAlert, userID)
	if f.Site != uuid.Nil {
		q.and(`a.site_id = ?`, f.Site)
	}
	if f.Status != "" {
		q.and(`a.status = ?`, f.Status)
	}
	if f.Before != uuid.Nil {
		q.and(`a.alert_id < ?`, f.Before)
	}
	q.add(` ORDER BY a.alert_id DESC LIMIT ?`, f.Limit)
	return s.readSiteAlerts(ctx, q.sql, q.args...)
}

// SiteAlert returns ErrNotFound also for an alert from a site that the user may not see.
func (s *Store) SiteAlert(ctx context.Context, userID, siteID, id uuid.UUID) (SiteAlert, error) {
	found, err := s.readSiteAlerts(ctx, selectSiteAlert+` AND a.site_id = $2 AND a.alert_id = $3`, userID, siteID, id)
	if err != nil {
		return SiteAlert{}, err
	}
	if len(found) == 0 {
		return SiteAlert{}, fmt.Errorf("%w: no alert %s", ErrNotFound, id)
	}
	return found[0], nil
}

func (s *Store) readSiteAlerts(ctx context.Context, sql string, args ...any) ([]SiteAlert, error) {
	rows, err := s.pool.Query(ctx, sql, args...)
	if err != nil {
		return nil, fmt.Errorf("read alerts of sites: %w", err)
	}
	alerts, err := pgx.CollectRows(rows, pgx.RowToStructByPos[SiteAlert])
	if err != nil {
		return nil, fmt.Errorf("read alerts of sites: %w", err)
	}
	return alerts, nil
}

// SharedEntries returns the changes of the shared watchlist after a record of the audit log, in their order, and the
// record of the last one. An empty record is the beginning. It returns ErrStartOver when the log has no such record.
func (s *Store) SharedEntries(ctx context.Context, after audit.Head, limit int) ([]exchange.Entry, audit.Head, error) {
	if after.Seq > 0 {
		var known bool
		err := s.pool.QueryRow(ctx, `SELECT EXISTS (SELECT FROM audit_records WHERE seq = $1 AND hash = $2)`, after.Seq, after.Hash).Scan(&known)
		if err != nil {
			return nil, after, fmt.Errorf("look for the record that a site knows: %w", err)
		}
		if !known {
			return nil, after, exchange.ErrStartOver
		}
	}
	rows, err := s.pool.Query(ctx, `
		SELECT w.id, `+inForce+`, w.plate, w.reason, w.priority, u.login, w.created_at, w.expires_at, r.seq, r.hash
		FROM watch_entries w JOIN users u ON u.id = w.created_by JOIN audit_records r ON r.seq = w.shared_revision
		WHERE w.shared_revision > $1 ORDER BY w.shared_revision LIMIT $2`, after.Seq, limit)
	if err != nil {
		return nil, after, fmt.Errorf("read the shared watchlist: %w", err)
	}
	upTo := after
	entries, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (exchange.Entry, error) {
		var e exchange.Entry
		var w exchange.Watched
		var inForce bool
		err := row.Scan(&e.ID, &inForce, &w.Plate, &w.Reason, &w.Priority, &w.AddedBy, &w.AddedAt, &w.ExpiresAt, &upTo.Seq, &upTo.Hash)
		if inForce {
			e.Watched = &w
		}
		return e, err
	})
	if err != nil {
		return nil, after, fmt.Errorf("read the shared watchlist: %w", err)
	}
	return entries, upTo, nil
}
