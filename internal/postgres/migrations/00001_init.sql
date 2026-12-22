-- +goose Up

-- Keys are UUIDv7 because later every site makes its own rows and they meet in one centre.

CREATE TABLE camera_groups (
    id   uuid PRIMARY KEY DEFAULT uuidv7(),
    name text NOT NULL CONSTRAINT camera_groups_unique_name UNIQUE
);

CREATE TABLE devices (
    id         uuid        PRIMARY KEY DEFAULT uuidv7(),
    name       text        NOT NULL CONSTRAINT devices_unique_name UNIQUE,
    -- SHA-256. The key is 256 random bits, so a slow hash would not make it harder to guess.
    key_hash   bytea       NOT NULL CONSTRAINT devices_unique_key UNIQUE,
    created_at timestamptz NOT NULL DEFAULT now(),
    revoked_at timestamptz
);

CREATE TABLE cameras (
    id        uuid PRIMARY KEY DEFAULT uuidv7(),
    name      text NOT NULL CONSTRAINT cameras_unique_name UNIQUE,
    group_id  uuid NOT NULL REFERENCES camera_groups ON DELETE RESTRICT,
    -- The device that reports for this camera. Another device may not.
    device_id uuid NOT NULL REFERENCES devices ON DELETE RESTRICT
);
CREATE INDEX cameras_by_group ON cameras (group_id);
CREATE INDEX cameras_by_device ON cameras (device_id);

CREATE TABLE users (
    id              uuid        PRIMARY KEY DEFAULT uuidv7(),
    login           text        NOT NULL CONSTRAINT users_unique_login UNIQUE
                                CONSTRAINT users_lower_case_login CHECK (login = lower(login) AND login <> ''),
    password_hash   text        NOT NULL,
    role            text        NOT NULL
                                CONSTRAINT users_known_role CHECK (role IN ('operator', 'analyst', 'supervisor', 'auditor')),
    failed_sign_ins integer     NOT NULL DEFAULT 0,
    locked_until    timestamptz,
    disabled_at     timestamptz,
    created_at      timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE user_camera_groups (
    user_id  uuid NOT NULL REFERENCES users ON DELETE CASCADE,
    group_id uuid NOT NULL REFERENCES camera_groups ON DELETE CASCADE,
    PRIMARY KEY (user_id, group_id)
);
CREATE INDEX user_camera_groups_by_group ON user_camera_groups (group_id);

CREATE TABLE sessions (
    token_hash bytea       PRIMARY KEY,
    user_id    uuid        NOT NULL REFERENCES users ON DELETE CASCADE,
    created_at timestamptz NOT NULL DEFAULT now(),
    expires_at timestamptz NOT NULL,
    CONSTRAINT sessions_expire_after_start CHECK (expires_at > created_at)
);
CREATE INDEX sessions_by_user ON sessions (user_id);
CREATE INDEX sessions_by_expiry ON sessions (expires_at);

CREATE TABLE watch_entries (
    id         uuid        PRIMARY KEY DEFAULT uuidv7(),
    plate      text        NOT NULL CONSTRAINT watch_entries_normalised_plate CHECK (plate ~ '^[A-Z0-9]{2,12}$'),
    reason     text        NOT NULL CONSTRAINT watch_entries_have_a_reason CHECK (length(btrim(reason)) >= 10),
    priority   text        NOT NULL CONSTRAINT watch_entries_known_priority CHECK (priority IN ('normal', 'high')),
    -- NULL for no end.
    expires_at timestamptz,
    created_by uuid        NOT NULL REFERENCES users ON DELETE RESTRICT,
    created_at timestamptz NOT NULL DEFAULT now(),
    removed_by uuid        REFERENCES users ON DELETE RESTRICT,
    removed_at timestamptz,
    CONSTRAINT watch_entries_expire_after_creation CHECK (expires_at > created_at),
    CONSTRAINT watch_entries_removed_by_someone CHECK ((removed_at IS NULL) = (removed_by IS NULL))
);
CREATE UNIQUE INDEX watch_entries_one_per_plate ON watch_entries (plate) WHERE removed_at IS NULL;

CREATE TABLE alerts (
    id              uuid        PRIMARY KEY DEFAULT uuidv7(),
    version         integer     NOT NULL DEFAULT 1,
    watch_entry_id  uuid        NOT NULL REFERENCES watch_entries ON DELETE RESTRICT,
    camera_id       uuid        NOT NULL REFERENCES cameras ON DELETE RESTRICT,
    status          text        NOT NULL DEFAULT 'new'
                                CONSTRAINT alerts_known_status CHECK (status IN ('new', 'acknowledged', 'closed')),
    plate_read      text        NOT NULL,
    lookalike       boolean     NOT NULL,
    sightings       integer     NOT NULL DEFAULT 1,
    first_seen_at   timestamptz NOT NULL,
    last_seen_at    timestamptz NOT NULL,
    acknowledged_by uuid        REFERENCES users ON DELETE RESTRICT,
    acknowledged_at timestamptz,
    closed_by       uuid        REFERENCES users ON DELETE RESTRICT,
    closed_at       timestamptz,
    outcome         text        CONSTRAINT alerts_known_outcome CHECK (outcome IN ('confirmed', 'false_match', 'no_action')),
    note            text        NOT NULL DEFAULT '',
    CONSTRAINT alerts_seen_in_order CHECK (first_seen_at <= last_seen_at),
    CONSTRAINT alerts_acknowledged_by_someone CHECK (
        (acknowledged_at IS NULL) = (acknowledged_by IS NULL) AND (status <> 'acknowledged' OR acknowledged_at IS NOT NULL)),
    CONSTRAINT alerts_closed_with_an_outcome CHECK (
        (status = 'closed') = (closed_at IS NOT NULL)
        AND (closed_at IS NULL) = (closed_by IS NULL)
        AND (closed_at IS NULL) = (outcome IS NULL))
);
CREATE INDEX alerts_by_status ON alerts (status, id DESC);
CREATE INDEX alerts_by_camera ON alerts (camera_id, id DESC);
CREATE INDEX alerts_open_by_entry ON alerts (watch_entry_id, camera_id, last_seen_at) WHERE status <> 'closed';

CREATE TABLE alert_sightings (
    watch_entry_id uuid        NOT NULL REFERENCES watch_entries ON DELETE RESTRICT,
    detection_id   uuid        NOT NULL,
    alert_id       uuid        NOT NULL REFERENCES alerts ON DELETE CASCADE,
    seen_at        timestamptz NOT NULL,
    -- The stream delivers at least once; this key makes the second delivery harmless.
    CONSTRAINT alert_sightings_count_once PRIMARY KEY (watch_entry_id, detection_id)
);
CREATE INDEX alert_sightings_by_alert ON alert_sightings (alert_id);

CREATE TABLE outbox (
    id         bigint      GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    subject    text        NOT NULL,
    message_id text        NOT NULL,
    payload    bytea       NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE audit_records (
    seq       bigint      PRIMARY KEY CONSTRAINT audit_records_count_from_one CHECK (seq > 0),
    at        timestamptz NOT NULL,
    -- The login as text, so that a record does not depend on the user's row.
    actor     text        NOT NULL,
    action    text        NOT NULL,
    object    text        NOT NULL,
    reason    text        NOT NULL,
    -- The hash covers this text. jsonb would store it reordered, json keeps it as written.
    details   json,
    remote_ip text        NOT NULL,
    prev_hash bytea       NOT NULL,
    hash      bytea       NOT NULL CONSTRAINT audit_records_sha256 CHECK (length(hash) = 32)
);
CREATE INDEX audit_records_by_actor ON audit_records (actor, seq DESC);
CREATE INDEX audit_records_by_action ON audit_records (action, seq DESC);

-- +goose StatementBegin
CREATE FUNCTION refuse_change() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION '% on % is not allowed', TG_OP, TG_TABLE_NAME USING ERRCODE = 'insufficient_privilege';
END
$$;
-- +goose StatementEnd
CREATE TRIGGER audit_records_only_grow BEFORE UPDATE OR DELETE OR TRUNCATE ON audit_records
    FOR EACH STATEMENT EXECUTE FUNCTION refuse_change();

-- Each service signs in with its own role and gets what it needs, down to the columns it changes.
-- deploy/postgres/roles.sh makes the roles.
GRANT SELECT ON devices, cameras TO cctv_ingest;

GRANT SELECT ON watch_entries, cameras TO cctv_alerter;
-- To lock the entry that a sighting belongs to.
GRANT UPDATE (id) ON watch_entries TO cctv_alerter;
GRANT SELECT, INSERT, UPDATE ON alerts TO cctv_alerter;
GRANT SELECT, INSERT ON alert_sightings TO cctv_alerter;
GRANT SELECT, INSERT, UPDATE, DELETE ON outbox TO cctv_alerter;

GRANT SELECT ON camera_groups, cameras, user_camera_groups TO cctv_api;
GRANT SELECT, UPDATE (failed_sign_ins, locked_until) ON users TO cctv_api;
GRANT SELECT, INSERT, DELETE ON sessions TO cctv_api;
GRANT SELECT, INSERT, UPDATE (removed_by, removed_at) ON watch_entries TO cctv_api;
GRANT SELECT, UPDATE (version, status, acknowledged_by, acknowledged_at, closed_by, closed_at, outcome, note) ON alerts TO cctv_api;
GRANT SELECT, INSERT, UPDATE, DELETE ON outbox TO cctv_api;
GRANT SELECT, INSERT ON audit_records TO cctv_api;

-- +goose Down
DROP TABLE audit_records, outbox, alert_sightings, alerts, watch_entries, sessions, user_camera_groups, users, cameras,
    devices, camera_groups;
DROP FUNCTION refuse_change();
