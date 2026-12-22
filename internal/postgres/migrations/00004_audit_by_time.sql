-- +goose NO TRANSACTION

-- +goose Up
-- For the latest time in the log, see Store.LicenceRecord. Built while the platform goes on writing records. A build that
-- was interrupted leaves a broken index behind.
DROP INDEX CONCURRENTLY IF EXISTS audit_records_by_time;
CREATE INDEX CONCURRENTLY audit_records_by_time ON audit_records (at);

-- +goose Down
DROP INDEX CONCURRENTLY IF EXISTS audit_records_by_time;
