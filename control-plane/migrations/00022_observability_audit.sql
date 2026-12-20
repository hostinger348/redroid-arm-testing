-- +goose Up
ALTER TABLE telemetry_http_minute ADD COLUMN threshold_violations_500 bigint NOT NULL DEFAULT 0 CHECK(threshold_violations_500>=0);
-- Historic buckets above 500ms are definite violations. Exact 500ms within
-- historic boundary buckets cannot be recovered from aggregated samples.
UPDATE telemetry_http_minute SET threshold_violations_500=samples WHERE bucket_ms=0 OR bucket_ms>500;
ALTER TABLE operations_incidents ADD COLUMN rollback_revision text;
ALTER TABLE operations_incidents ADD COLUMN rollback_completed_at timestamptz;
-- +goose Down
ALTER TABLE operations_incidents DROP COLUMN rollback_completed_at, DROP COLUMN rollback_revision;
ALTER TABLE telemetry_http_minute DROP COLUMN threshold_violations_500;
