-- +goose Up

-- At a centre: its own authority, which signs the certificates of its sites.
CREATE TABLE centre (
    singleton   boolean     PRIMARY KEY DEFAULT true CONSTRAINT centre_is_one CHECK (singleton),
    -- HOST:PORT under which the sites reach it.
    address     text        NOT NULL,
    certificate bytea       NOT NULL,
    -- Sealed with a key that the database does not have.
    private_key bytea       NOT NULL,
    created_at  timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE sites (
    id         uuid        PRIMARY KEY DEFAULT uuidv7(),
    name       text        NOT NULL CONSTRAINT sites_have_a_name CHECK (length(btrim(name)) BETWEEN 1 AND 100),
    -- Who sees this group sees the alerts of the site and may search there.
    group_id   uuid        NOT NULL REFERENCES camera_groups ON DELETE RESTRICT,
    -- SHA-256 of the public key that the site proves to have when it connects.
    key_hash   bytea       NOT NULL CONSTRAINT sites_unique_key UNIQUE CONSTRAINT sites_sha256 CHECK (length(key_hash) = 32),
    added_at   timestamptz NOT NULL DEFAULT now(),
    removed_at timestamptz
);
CREATE UNIQUE INDEX sites_one_per_name ON sites (name) WHERE removed_at IS NULL;
CREATE INDEX sites_by_group ON sites (group_id);

-- What a site said about itself last.
CREATE TABLE site_status (
    site_id            uuid        PRIMARY KEY REFERENCES sites ON DELETE CASCADE,
    seen_at            timestamptz NOT NULL,
    version            text        NOT NULL,
    cameras            integer     NOT NULL,
    cameras_recorded   integer     NOT NULL,
    -- Those among them that send no video.
    cameras_offline    integer     NOT NULL,
    licence            text        NOT NULL,
    alerts_waiting     integer     NOT NULL,
    certificate_until  timestamptz NOT NULL,
    -- Its clock minus the one here.
    clock_ahead        interval    NOT NULL,
    -- The record of the site's audit log that is remembered here, so that nobody there can rewrite the log unnoticed.
    audit_seq          bigint      NOT NULL,
    audit_hash         bytea       NOT NULL,
    -- When the site last showed it. NULL until then.
    audit_confirmed_at timestamptz,
    -- Empty while the log is the one that is remembered.
    audit_problem      text        NOT NULL DEFAULT ''
);

-- Alerts at the sites on plates that this centre looks for. The sites own them, so nothing here changes them.
CREATE TABLE site_alerts (
    site_id        uuid        NOT NULL REFERENCES sites ON DELETE RESTRICT,
    alert_id       uuid        NOT NULL,
    version        integer     NOT NULL CONSTRAINT site_alerts_count_versions CHECK (version > 0),
    watch_entry_id uuid        NOT NULL REFERENCES watch_entries ON DELETE RESTRICT,
    camera_id      uuid        NOT NULL,
    camera_name    text        NOT NULL,
    plate_read     text        NOT NULL,
    lookalike      boolean     NOT NULL,
    status         text        NOT NULL CONSTRAINT site_alerts_known_status CHECK (status IN ('new', 'acknowledged', 'closed')),
    sightings      integer     NOT NULL,
    first_seen_at  timestamptz NOT NULL,
    last_seen_at   timestamptz NOT NULL,
    handled_by     text,
    handled_at     timestamptz,
    outcome        text        CONSTRAINT site_alerts_known_outcome CHECK (outcome IN ('confirmed', 'false_match', 'no_action')),
    note           text        NOT NULL,
    received_at    timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (site_id, alert_id)
);
CREATE INDEX site_alerts_newest ON site_alerts (alert_id DESC);
CREATE INDEX site_alerts_by_status ON site_alerts (status, alert_id DESC);
CREATE INDEX site_alerts_by_entry ON site_alerts (watch_entry_id);

-- At a site: the key that it has asked a certificate for. It does not touch the connection that the site has.
CREATE TABLE uplink_request (
    singleton   boolean     PRIMARY KEY DEFAULT true CONSTRAINT uplink_request_is_one CHECK (singleton),
    private_key bytea       NOT NULL,
    created_at  timestamptz NOT NULL DEFAULT now()
);

-- At a site: its connection to a centre.
CREATE TABLE uplink (
    singleton          boolean     PRIMARY KEY DEFAULT true CONSTRAINT uplink_is_one CHECK (singleton),
    -- The id that the centre gave to this site.
    site_id            uuid        NOT NULL,
    site_name          text        NOT NULL,
    address            text        NOT NULL,
    authority          bytea       NOT NULL,
    certificate        bytea       NOT NULL,
    private_key        bytea       NOT NULL,
    -- Whether the centre may search the detections of this site.
    searches           boolean     NOT NULL DEFAULT true,
    joined_at          timestamptz NOT NULL DEFAULT now(),
    -- When the centre last answered, and what is wrong since then.
    contacted_at       timestamptz,
    problem            text        NOT NULL DEFAULT '',
    -- The record of the centre's audit log for the newest change of its watchlist that is here. NULL before the first.
    list_seq           bigint,
    list_hash          bytea,
    -- The alert that the centre confirmed last. NULL before the first.
    confirmed_alert_id uuid,
    confirmed_version  integer,
    CONSTRAINT uplink_knows_a_record_with_its_hash CHECK ((list_seq IS NULL) = (list_hash IS NULL)),
    CONSTRAINT uplink_knows_an_alert_with_its_version CHECK ((confirmed_alert_id IS NULL) = (confirmed_version IS NULL))
);

ALTER TABLE watch_entries
    -- At a centre, for an entry that all sites look for: the audit record of its last change. The log has one order, and a
    -- record becomes visible in that order, so a site that asks for what came after its last one misses nothing.
    ADD COLUMN shared_revision bigint CONSTRAINT watch_entries_one_per_revision UNIQUE,
    -- At a site, for an entry of the centre: who added it there. Only the centre changes it.
    ADD COLUMN centre_user text,
    ALTER COLUMN created_by DROP NOT NULL,
    ADD CONSTRAINT watch_entries_added_here_or_there CHECK ((created_by IS NULL) = (centre_user IS NOT NULL)),
    ADD CONSTRAINT watch_entries_shared_by_their_owner CHECK (shared_revision IS NULL OR centre_user IS NULL),
    DROP CONSTRAINT watch_entries_removed_by_someone,
    ADD CONSTRAINT watch_entries_removed_by_someone CHECK (
        CASE WHEN centre_user IS NULL THEN (removed_at IS NULL) = (removed_by IS NULL) ELSE removed_by IS NULL END);
-- The site and the centre may look for the same plate, each for its own reason. The centre itself keeps its plates apart.
DROP INDEX watch_entries_one_per_plate;
CREATE UNIQUE INDEX watch_entries_one_per_plate ON watch_entries (plate) WHERE removed_at IS NULL AND centre_user IS NULL;

-- At a site, for an alert on a plate of the centre: the version that the centre has confirmed, 0 for none. NULL for an
-- alert that is no business of the centre.
ALTER TABLE alerts ADD COLUMN centre_version integer;

GRANT SELECT ON centre, sites TO cctv_centre;
GRANT SELECT, INSERT, UPDATE ON site_status, site_alerts TO cctv_centre;
GRANT SELECT (id, plate, reason, priority, expires_at, created_by, created_at, removed_at, shared_revision) ON watch_entries TO cctv_centre;
GRANT SELECT (id, login) ON users TO cctv_centre;
GRANT SELECT, INSERT, UPDATE, DELETE ON outbox TO cctv_centre;
GRANT SELECT, INSERT ON audit_records TO cctv_centre;

GRANT SELECT, UPDATE (certificate, contacted_at, problem, list_seq, list_hash, confirmed_alert_id, confirmed_version) ON uplink TO cctv_uplink;
GRANT SELECT, INSERT, UPDATE (removed_at) ON watch_entries TO cctv_uplink;
GRANT SELECT, UPDATE (centre_version) ON alerts TO cctv_uplink;
GRANT SELECT ON cameras, camera_groups TO cctv_uplink;
GRANT SELECT (id, login) ON users TO cctv_uplink;
GRANT SELECT, INSERT ON audit_records TO cctv_uplink;
-- For its licence and for what it tells the centre about itself.
GRANT SELECT ON installation, licences TO cctv_uplink;
GRANT SELECT (id, revoked_at) ON devices TO cctv_uplink;
GRANT SELECT (camera_id, online, since, checked_at) ON camera_streams TO cctv_uplink;

GRANT SELECT ON sites, site_status, site_alerts TO cctv_api;
-- Whether this installation is a centre or a site, not the keys.
GRANT SELECT (singleton) ON centre, uplink TO cctv_api;
GRANT SELECT (singleton) ON centre TO cctv_uplink;
GRANT UPDATE (shared_revision) ON watch_entries TO cctv_api;

-- +goose Down
DROP TABLE uplink, uplink_request, site_alerts, site_status, sites, centre;
ALTER TABLE alerts DROP COLUMN centre_version;
DROP INDEX watch_entries_one_per_plate;
CREATE UNIQUE INDEX watch_entries_one_per_plate ON watch_entries (plate) WHERE removed_at IS NULL;
ALTER TABLE watch_entries
    DROP CONSTRAINT watch_entries_removed_by_someone,
    ADD CONSTRAINT watch_entries_removed_by_someone CHECK ((removed_at IS NULL) = (removed_by IS NULL)),
    ALTER COLUMN created_by SET NOT NULL,
    DROP COLUMN centre_user,
    DROP COLUMN shared_revision;
