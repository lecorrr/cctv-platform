-- +goose Up

-- Sorted by camera because most searches name cameras; docs/adr/0003 has the measurements.
-- The stream delivers at least once, so a detection can be inserted twice. A merge drops the second row later,
-- and until then every query reads one row per id.
CREATE TABLE detections (
    id               UUID,
    camera_id        UUID,
    device_id        UUID,
    seen_at          DateTime64(3, 'UTC'),
    received_at      DateTime64(3, 'UTC'),
    plate            String,
    plate_confidence Float32,
    vehicle_class    LowCardinality(String),
    colour           LowCardinality(String),
    snapshot_key     String
)
ENGINE = ReplacingMergeTree
PARTITION BY toYYYYMMDD(seen_at)
ORDER BY (camera_id, seen_at, id)
TTL toDateTime(seen_at) + INTERVAL 92 DAY
SETTINGS ttl_only_drop_parts = 1;

-- The same detections sorted by plate, for "where was this car".
CREATE TABLE plate_sightings (
    id               UUID,
    camera_id        UUID,
    device_id        UUID,
    seen_at          DateTime64(3, 'UTC'),
    received_at      DateTime64(3, 'UTC'),
    plate            String,
    plate_confidence Float32,
    vehicle_class    LowCardinality(String),
    colour           LowCardinality(String),
    snapshot_key     String
)
ENGINE = ReplacingMergeTree
PARTITION BY toYYYYMM(seen_at)
ORDER BY (plate, seen_at, id)
TTL toDateTime(seen_at) + INTERVAL 92 DAY;

CREATE MATERIALIZED VIEW detections_to_plate_sightings TO plate_sightings AS
SELECT * FROM detections WHERE plate != '';

-- Every plate once: a misread plate is looked for among millions of strings, not among all detections.
CREATE TABLE plates (
    plate     String,
    last_seen SimpleAggregateFunction(max, DateTime64(3, 'UTC'))
)
ENGINE = AggregatingMergeTree
ORDER BY plate
TTL toDateTime(last_seen) + INTERVAL 92 DAY;

CREATE MATERIALIZED VIEW detections_to_plates TO plates AS
SELECT plate, max(seen_at) AS last_seen FROM detections WHERE plate != '' GROUP BY plate;

-- +goose Down
DROP VIEW detections_to_plates;
DROP VIEW detections_to_plate_sightings;
DROP TABLE plates;
DROP TABLE plate_sightings;
DROP TABLE detections;
