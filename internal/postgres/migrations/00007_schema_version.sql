-- +goose Up
-- A service is ready only when the schema is the one that it needs, see Store.Ready.
GRANT SELECT ON goose_db_version TO cctv_ingest, cctv_alerter, cctv_recorder, cctv_api, cctv_centre, cctv_uplink;

-- +goose Down
REVOKE SELECT ON goose_db_version FROM cctv_ingest, cctv_alerter, cctv_recorder, cctv_api, cctv_centre, cctv_uplink;
