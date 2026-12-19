-- +goose Up
ALTER TABLE tenants ADD COLUMN artifact_retention_days integer NOT NULL DEFAULT 30 CHECK (artifact_retention_days BETWEEN 7 AND 90);
ALTER TABLE tenants ADD COLUMN allow_session_retention boolean NOT NULL DEFAULT false;
ALTER TABLE workflow_sessions ADD COLUMN retention_days integer CHECK (retention_days BETWEEN 7 AND 90);
ALTER TABLE workflow_artifacts ADD COLUMN expires_at timestamptz;
UPDATE workflow_artifacts SET expires_at=created_at+interval '30 days';
ALTER TABLE workflow_artifacts ALTER COLUMN expires_at SET NOT NULL;
CREATE INDEX workflow_artifacts_expiry_idx ON workflow_artifacts(expires_at);

-- +goose Down
DROP INDEX workflow_artifacts_expiry_idx;
ALTER TABLE workflow_artifacts DROP COLUMN expires_at;
ALTER TABLE workflow_sessions DROP COLUMN retention_days;
ALTER TABLE tenants DROP COLUMN allow_session_retention;
ALTER TABLE tenants DROP COLUMN artifact_retention_days;
