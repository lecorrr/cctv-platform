-- +goose Up

-- Where the video of a camera comes from, and how the recorder last found it.
CREATE TABLE camera_streams (
    camera_id    uuid        PRIMARY KEY REFERENCES cameras ON DELETE CASCADE,
    -- Without the user and the password, for people to read.
    address      text        NOT NULL,
    -- With them, sealed with a key that the database does not have.
    source       bytea       NOT NULL,
    connected_at timestamptz NOT NULL DEFAULT now(),
    online       boolean     NOT NULL DEFAULT false,
    -- Since when it is online, or is not.
    since        timestamptz NOT NULL DEFAULT now(),
    problem      text        NOT NULL DEFAULT '',
    -- NULL until the recorder has looked for the first time.
    checked_at   timestamptz
);

CREATE TABLE alert_videos (
    alert_id    uuid        PRIMARY KEY REFERENCES alerts ON DELETE CASCADE,
    camera_id   uuid        NOT NULL REFERENCES cameras ON DELETE RESTRICT,
    state       text        NOT NULL DEFAULT 'pending'
                            CONSTRAINT alert_videos_known_state CHECK (state IN ('pending', 'stored', 'missing')),
    -- What is wanted, and once it is stored what it shows.
    starts_at   timestamptz NOT NULL,
    ends_at     timestamptz NOT NULL,
    next_try_at timestamptz,
    file        text,
    size_bytes  bigint,
    sha256      bytea       CONSTRAINT alert_videos_sha256 CHECK (length(sha256) = 32),
    CONSTRAINT alert_videos_end_after_start CHECK (starts_at < ends_at),
    CONSTRAINT alert_videos_pending_are_tried_again CHECK ((state = 'pending') = (next_try_at IS NOT NULL)),
    CONSTRAINT alert_videos_stored_have_a_file CHECK (
        (state = 'stored') = (file IS NOT NULL)
        AND (file IS NULL) = (size_bytes IS NULL)
        AND (file IS NULL) = (sha256 IS NULL))
);
CREATE INDEX alert_videos_by_camera ON alert_videos (camera_id);
CREATE INDEX alert_videos_due ON alert_videos (next_try_at) WHERE state = 'pending';

GRANT SELECT ON cameras TO cctv_recorder;
GRANT SELECT, UPDATE (online, since, problem, checked_at) ON camera_streams TO cctv_recorder;
GRANT SELECT, INSERT, UPDATE ON alert_videos TO cctv_recorder;
GRANT INSERT ON outbox TO cctv_recorder;
GRANT SELECT, INSERT ON audit_records TO cctv_recorder;

-- Not the source, which the API has no use for.
GRANT SELECT (camera_id, online, since, checked_at) ON camera_streams TO cctv_api;
GRANT SELECT ON alert_videos TO cctv_api;

-- +goose Down
DROP TABLE alert_videos, camera_streams;
