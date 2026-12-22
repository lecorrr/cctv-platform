package postgres

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/lecorrr/cctv-platform/internal/audit"
)

type Camera struct {
	ID    uuid.UUID
	Name  string
	Group string

	// How the recorder last found its video. Nil when it has none, or nobody has looked yet.
	Online    *bool
	Since     *time.Time
	CheckedAt *time.Time
}

// Every read of alerts and cameras by a user goes through this condition. $1 is the user.
const visibleCameras = `SELECT c.id FROM cameras c JOIN user_camera_groups g ON g.group_id = c.group_id WHERE g.user_id = $1`

func (s *Store) VisibleCameras(ctx context.Context, userID uuid.UUID) ([]Camera, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT c.id, c.name, g.name, s.online, s.since, s.checked_at
		FROM cameras c JOIN camera_groups g ON g.id = c.group_id LEFT JOIN camera_streams s ON s.camera_id = c.id
		WHERE c.id IN (`+visibleCameras+`)
		ORDER BY g.name, c.name`, userID)
	if err != nil {
		return nil, fmt.Errorf("read cameras: %w", err)
	}
	cameras, err := pgx.CollectRows(rows, pgx.RowToStructByPos[Camera])
	if err != nil {
		return nil, fmt.Errorf("read cameras: %w", err)
	}
	return cameras, nil
}

func (s *Store) CameraGroups(ctx context.Context, userID uuid.UUID) ([]string, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT g.name FROM camera_groups g JOIN user_camera_groups u ON u.group_id = g.id
		WHERE u.user_id = $1 ORDER BY g.name`, userID)
	if err != nil {
		return nil, fmt.Errorf("read camera groups: %w", err)
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read camera groups: %w", err)
	}
	return names, nil
}

// Device is a camera or an analytics server that reports detections for its cameras.
type Device struct {
	ID      uuid.UUID
	KeyHash [32]byte
	Cameras []uuid.UUID
}

func (s *Store) ActiveDevices(ctx context.Context) ([]Device, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT d.id, d.key_hash, array_agg(c.id)
		FROM devices d JOIN cameras c ON c.device_id = d.id
		WHERE d.revoked_at IS NULL
		GROUP BY d.id`)
	if err != nil {
		return nil, fmt.Errorf("read devices: %w", err)
	}
	devices, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Device, error) {
		var d Device
		var hash []byte
		if err := row.Scan(&d.ID, &hash, &d.Cameras); err != nil {
			return Device{}, err
		}
		if copy(d.KeyHash[:], hash) != len(d.KeyHash) {
			return Device{}, fmt.Errorf("device %s: the key hash has %d bytes", d.ID, len(hash))
		}
		return d, nil
	})
	if err != nil {
		return nil, fmt.Errorf("read devices: %w", err)
	}
	return devices, nil
}

type NewCamera struct {
	Name  string
	Group string
}

// AddDevice registers a device with its cameras and creates the groups that do not exist yet.
// It returns the ids of the cameras in the order given.
func (s *Store) AddDevice(ctx context.Context, actor, name, key string, cameras []NewCamera) ([]uuid.UUID, error) {
	ids := make([]uuid.UUID, 0, len(cameras))
	err := s.inTx(ctx, func(tx pgx.Tx) error {
		var deviceID uuid.UUID
		err := tx.QueryRow(ctx, `INSERT INTO devices (name, key_hash) VALUES ($1, $2) RETURNING id`, name, hashToken(key)).Scan(&deviceID)
		if violates(err, "devices_unique_name") {
			return fmt.Errorf("%w: a device named %s exists", ErrConflict, name)
		}
		if err != nil {
			return fmt.Errorf("add device: %w", err)
		}
		for _, c := range cameras {
			if _, err := tx.Exec(ctx, `INSERT INTO camera_groups (name) VALUES ($1) ON CONFLICT DO NOTHING`, c.Group); err != nil {
				return fmt.Errorf("add camera group: %w", err)
			}
			var id uuid.UUID
			err := tx.QueryRow(ctx, `
				INSERT INTO cameras (name, group_id, device_id) SELECT $1, id, $3 FROM camera_groups WHERE name = $2 RETURNING id`,
				c.Name, c.Group, deviceID).Scan(&id)
			if violates(err, "cameras_unique_name") {
				return fmt.Errorf("%w: a camera named %s exists", ErrConflict, c.Name)
			}
			if err != nil {
				return fmt.Errorf("add camera: %w", err)
			}
			ids = append(ids, id)
		}
		return appendAudit(ctx, tx, audit.Entry{Actor: actor, Action: audit.DeviceAdded, Object: name,
			Details: audit.Details("cameras", len(cameras))})
	})
	if err != nil {
		return nil, err
	}
	return ids, nil
}

// RevokeDevice makes ingest refuse the device as soon as it reads the devices again.
func (s *Store) RevokeDevice(ctx context.Context, actor, name string) error {
	return s.changeDevice(ctx, audit.Entry{Actor: actor, Action: audit.DeviceRevoked, Object: name},
		`UPDATE devices SET revoked_at = now() WHERE name = $1 AND revoked_at IS NULL`, name)
}

// ReplaceDeviceKey also brings a revoked device back.
func (s *Store) ReplaceDeviceKey(ctx context.Context, actor, name, key string) error {
	return s.changeDevice(ctx, audit.Entry{Actor: actor, Action: audit.DeviceKeyReplaced, Object: name},
		`UPDATE devices SET key_hash = $2, revoked_at = NULL WHERE name = $1`, name, hashToken(key))
}

func (s *Store) changeDevice(ctx context.Context, entry audit.Entry, sql string, args ...any) error {
	return s.inTx(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, sql, args...)
		if err != nil {
			return fmt.Errorf("change device: %w", err)
		}
		if tag.RowsAffected() == 0 {
			return fmt.Errorf("%w: no active device %s", ErrNotFound, entry.Object)
		}
		return appendAudit(ctx, tx, entry)
	})
}
