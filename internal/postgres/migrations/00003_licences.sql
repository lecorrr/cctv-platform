-- +goose Up

-- What a licence is made out to. "cctvctl setup" writes the row together with its audit record.
CREATE TABLE installation (
    id        uuid    PRIMARY KEY DEFAULT gen_random_uuid(),
    -- There is only one.
    singleton boolean NOT NULL DEFAULT true CONSTRAINT installation_is_one UNIQUE CHECK (singleton)
);

-- The one that was installed last counts. The text is as the vendor signed it, and the signature is checked whenever it
-- is read, so changing a row gains nothing.
CREATE TABLE licences (
    id           uuid        PRIMARY KEY,
    text         text        NOT NULL,
    installed_at timestamptz NOT NULL DEFAULT now()
);

GRANT SELECT ON installation, licences TO cctv_api;
-- To count the active cameras. Not the hashes of the keys.
GRANT SELECT (id, revoked_at) ON devices TO cctv_api;

-- +goose Down
REVOKE SELECT (id, revoked_at) ON devices FROM cctv_api;
DROP TABLE licences, installation;
