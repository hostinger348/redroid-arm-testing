-- +goose Up
ALTER TABLE workflow_sessions ADD COLUMN attempt_number integer NOT NULL DEFAULT 1 CHECK (attempt_number BETWEEN 1 AND 2);
ALTER TABLE workflow_artifacts ADD COLUMN attempt_number integer NOT NULL DEFAULT 1 CHECK (attempt_number BETWEEN 1 AND 2);
ALTER TABLE workflow_artifacts DROP CONSTRAINT workflow_artifacts_run_id_session_id_name_key;
ALTER TABLE workflow_artifacts ADD CONSTRAINT workflow_artifacts_attempt_key UNIQUE NULLS NOT DISTINCT (run_id,session_id,attempt_number,name);

-- +goose Down
ALTER TABLE workflow_artifacts DROP CONSTRAINT workflow_artifacts_attempt_key;
ALTER TABLE workflow_artifacts ADD UNIQUE NULLS NOT DISTINCT (run_id,session_id,name);
ALTER TABLE workflow_artifacts DROP COLUMN attempt_number;
ALTER TABLE workflow_sessions DROP COLUMN attempt_number;
