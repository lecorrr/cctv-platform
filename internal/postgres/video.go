package postgres

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/lecorrr/cctv-platform/internal/alert"
	"github.com/lecorrr/cctv-platform/internal/audit"
	"github.com/lecorrr/cctv-platform/internal/video"
)

// Stream is where the video of a camera comes from. The source is sealed for the id of the camera.
type Stream struct {
	CameraID uuid.UUID
	Source   []byte
}

func (s *Store) Streams(ctx context.Context) ([]Stream, error) {
	rows, err := s.pool.Query(ctx, `SELECT camera_id, source FROM camera_streams`)
	if err != nil {
		return nil, fmt.Errorf("read streams: %w", err)
	}
	streams, err := pgx.CollectRows(rows, pgx.RowToStructByPos[Stream])
	if err != nil {
		return nil, fmt.Errorf("read streams: %w", err)
	}
	return streams, nil
}

// StreamState is how the recorder found a stream.
type StreamState struct {
	CameraID uuid.UUID
	Online   bool
	// Only when it is online: the recording server knows it better than whoever looks every few seconds.
	Since   time.Time
	Problem string
}

// SaveStreamStates writes what has changed, and once a minute the rest too, which shows that somebody still looks.
func (s *Store) SaveStreamStates(ctx context.Context, states []StreamState) error {
	ids, online, problems := make([]uuid.UUID, len(states)), make([]bool, len(states)), make([]string, len(states))
	since := make([]time.Time, len(states))
	for i, st := range states {
		ids[i], online[i], since[i], problems[i] = st.CameraID, st.Online, st.Since, st.Problem
	}
	_, err := s.pool.Exec(ctx, `
		UPDATE camera_streams s SET
			since = CASE WHEN n.online THEN n.since WHEN s.online THEN now() ELSE s.since END,
			online = n.online, problem = n.problem, checked_at = now()
		FROM unnest($1::uuid[], $2::boolean[], $3::timestamptz[], $4::text[]) n (camera_id, online, since, problem)
		WHERE s.camera_id = n.camera_id
		  AND ((s.online, s.problem) <> (n.online, n.problem) OR n.online AND s.since <> n.since
		       OR s.checked_at IS NULL OR s.checked_at < now() - interval '1 minute')`,
		ids, online, since, problems)
	if err != nil {
		return fmt.Errorf("write the state of the streams: %w", err)
	}
	return nil
}

// PlanVideos notes that the videos of new alerts are wanted. It passes over alerts from cameras that had no video
// then, and those already noted. It returns ErrRefused for an alert that does not exist.
func (s *Store) PlanVideos(ctx context.Context, alerts []alert.Raised) error {
	n := len(alerts)
	ids, cameras := make([]uuid.UUID, n), make([]uuid.UUID, n)
	seen, from, to, ready := make([]time.Time, n), make([]time.Time, n), make([]time.Time, n), make([]time.Time, n)
	for i, a := range alerts {
		span := video.Around(a.SeenAt)
		ids[i], cameras[i], seen[i], from[i], to[i], ready[i] = a.ID, a.CameraID, a.SeenAt, span.From, span.To, span.ReadyAt()
	}
	_, err := s.pool.Exec(ctx, `
		INSERT INTO alert_videos (alert_id, camera_id, starts_at, ends_at, next_try_at)
		SELECT n.alert_id, n.camera_id, n.starts_at, n.ends_at, n.ready_at
		FROM unnest($1::uuid[], $2::uuid[], $3::timestamptz[], $4::timestamptz[], $5::timestamptz[], $6::timestamptz[])
		     n (alert_id, camera_id, seen_at, starts_at, ends_at, ready_at)
		JOIN camera_streams s ON s.camera_id = n.camera_id AND s.connected_at <= n.seen_at
		ON CONFLICT (alert_id) DO NOTHING`, ids, cameras, seen, from, to, ready)
	if err != nil {
		return markRefused(fmt.Errorf("plan videos: %w", err))
	}
	return nil
}

// TakeDueVideos returns videos that can be cut now. Whoever takes one has half a minute before it is offered again,
// and longer the older it is.
func (s *Store) TakeDueVideos(ctx context.Context, limit int) ([]alert.Video, error) {
	rows, err := s.pool.Query(ctx, `
		UPDATE alert_videos SET next_try_at = now() + greatest(interval '30 seconds', least(now() - ends_at, interval '10 minutes'))
		WHERE alert_id IN (
			SELECT alert_id FROM alert_videos WHERE state = 'pending' AND next_try_at <= now()
			ORDER BY next_try_at LIMIT $1 FOR UPDATE SKIP LOCKED)
		RETURNING alert_id, camera_id, state, starts_at, ends_at`, limit)
	if err != nil {
		return nil, fmt.Errorf("take videos: %w", err)
	}
	videos, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (alert.Video, error) {
		var v alert.Video
		err := row.Scan(&v.AlertID, &v.CameraID, &v.State, &v.From, &v.To)
		return v, err
	})
	if err != nil {
		return nil, fmt.Errorf("take videos: %w", err)
	}
	return videos, nil
}

// FinishVideo stores what became of a video, tells the operators, and puts the hash of the file into the audit log,
// where nobody can change it without breaking the chain. Of two who finish the same video the first one counts.
func (s *Store) FinishVideo(ctx context.Context, v alert.Video) error {
	return s.inTx(ctx, func(tx pgx.Tx) error {
		var file *string
		var size *int64
		if v.State == alert.VideoStored {
			file, size = &v.File, &v.Size
		}
		tag, err := tx.Exec(ctx, `
			UPDATE alert_videos SET state = $2, starts_at = $3, ends_at = $4, next_try_at = NULL, file = $5, size_bytes = $6, sha256 = $7
			WHERE alert_id = $1 AND state = 'pending'`, v.AlertID, v.State, v.From, v.To, file, size, v.SHA256)
		if err != nil {
			return fmt.Errorf("finish video: %w", err)
		}
		if tag.RowsAffected() == 0 {
			return nil
		}
		if err := writeOutbox(ctx, tx, v.Subject(), v.MessageID(), v.ToProto()); err != nil {
			return err
		}
		if v.State != alert.VideoStored {
			return nil
		}
		return appendAudit(ctx, tx, audit.Entry{Actor: "recorder", Action: audit.VideoStored, Object: v.AlertID.String(),
			Details: audit.Details("file", v.File, "sha256", hex.EncodeToString(v.SHA256), "size", v.Size, "from", v.From.UTC(), "to", v.To.UTC())})
	})
}

func (s *Store) CountVideos(ctx context.Context) (map[alert.VideoState]int, error) {
	rows, err := s.pool.Query(ctx, `SELECT state, count(*) FROM alert_videos GROUP BY state`)
	if err != nil {
		return nil, fmt.Errorf("count videos: %w", err)
	}
	counts := map[alert.VideoState]int{}
	var state alert.VideoState
	var count int
	_, err = pgx.ForEachRow(rows, []any{&state, &count}, func() error {
		counts[state] = count
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("count videos: %w", err)
	}
	return counts, nil
}

// CameraVideo is a camera as the administrator sees it.
type CameraVideo struct {
	Camera
	// Nil when it has no video.
	Address *string
	Problem *string
}

func (s *Store) AllCameras(ctx context.Context) ([]CameraVideo, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT c.id, c.name, g.name, s.online, s.since, s.checked_at, s.address, s.problem
		FROM cameras c JOIN camera_groups g ON g.id = c.group_id LEFT JOIN camera_streams s ON s.camera_id = c.id
		ORDER BY g.name, c.name`)
	if err != nil {
		return nil, fmt.Errorf("read cameras: %w", err)
	}
	cameras, err := pgx.CollectRows(rows, pgx.RowToStructByPos[CameraVideo])
	if err != nil {
		return nil, fmt.Errorf("read cameras: %w", err)
	}
	return cameras, nil
}

// ConnectStream gives a camera its video, or another address. The source is sealed for the camera's id, so seal gets it.
func (s *Store) ConnectStream(ctx context.Context, actor, camera, address string, seal func(uuid.UUID) []byte) error {
	return s.inTx(ctx, func(tx pgx.Tx) error {
		var id uuid.UUID
		err := tx.QueryRow(ctx, `SELECT id FROM cameras WHERE name = $1`, camera).Scan(&id)
		if errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("%w: no camera %s", ErrNotFound, camera)
		}
		if err != nil {
			return fmt.Errorf("find camera: %w", err)
		}
		_, err = tx.Exec(ctx, `
			INSERT INTO camera_streams (camera_id, address, source) VALUES ($1, $2, $3)
			ON CONFLICT (camera_id) DO UPDATE SET address = excluded.address, source = excluded.source`, id, address, seal(id))
		if err != nil {
			return fmt.Errorf("connect stream: %w", err)
		}
		return appendAudit(ctx, tx, audit.Entry{Actor: actor, Action: audit.CameraConnected, Object: camera, Details: audit.Details("address", address)})
	})
}

// DisconnectStream stops the recording of a camera. The videos of its alerts stay.
func (s *Store) DisconnectStream(ctx context.Context, actor, camera string) error {
	return s.inTx(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `DELETE FROM camera_streams WHERE camera_id = (SELECT id FROM cameras WHERE name = $1)`, camera)
		if err != nil {
			return fmt.Errorf("disconnect stream: %w", err)
		}
		if tag.RowsAffected() == 0 {
			return fmt.Errorf("%w: no video from a camera %s", ErrNotFound, camera)
		}
		return appendAudit(ctx, tx, audit.Entry{Actor: actor, Action: audit.CameraRemoved, Object: camera})
	})
}
