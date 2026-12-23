-- +goose NO TRANSACTION

-- +goose Up
-- What the centre has not confirmed yet. It holds a few rows however many alerts there are, so asking costs nothing.
DROP INDEX CONCURRENTLY IF EXISTS alerts_for_the_centre;
CREATE INDEX CONCURRENTLY alerts_for_the_centre ON alerts (id) WHERE version > centre_version;

-- +goose Down
DROP INDEX CONCURRENTLY IF EXISTS alerts_for_the_centre;
