-- +goose Up
ALTER TABLE workflow_runs ADD COLUMN rolling_parallel integer CHECK (rolling_parallel BETWEEN 1 AND 10);
ALTER TABLE workflow_runs ADD COLUMN warm_pool_per_key integer NOT NULL DEFAULT 0 CHECK (warm_pool_per_key BETWEEN 0 AND 10);
ALTER TABLE workflow_sessions ALTER COLUMN worker_id DROP NOT NULL;
ALTER TABLE workflow_sessions ADD COLUMN rolling_state text CHECK (rolling_state IN ('waiting','warming','warm','installing','executing','evicting','stopping','done'));
ALTER TABLE workflow_sessions ADD COLUMN dispatch_payload jsonb;
ALTER TABLE workflow_sessions ADD COLUMN capture_kind text;
ALTER TABLE workflow_sessions ADD COLUMN warm_since timestamptz;
ALTER TABLE workflow_sessions ADD COLUMN warm_checked_at timestamptz;
ALTER TABLE workflow_sessions ADD COLUMN health_command_id uuid REFERENCES worker_commands(id);
ALTER TABLE workflow_sessions ADD COLUMN batch_position integer;
ALTER TABLE workflow_sessions ADD COLUMN stop_attempts integer NOT NULL DEFAULT 0;
ALTER TABLE workflow_sessions ADD COLUMN install_payload jsonb;
ALTER TABLE workflow_sessions ADD COLUMN install_command_id uuid REFERENCES worker_commands(id);
DROP INDEX workflow_sessions_exclusive_idx;
CREATE UNIQUE INDEX workflow_sessions_exclusive_idx ON workflow_sessions(profile_id) WHERE state IN ('queued','running','cancel_requested') OR rolling_state <> 'done';
CREATE INDEX workflow_rolling_idx ON workflow_sessions(run_id,batch_position) WHERE rolling_state IS NOT NULL AND rolling_state <> 'done';

-- +goose Down
DROP INDEX workflow_rolling_idx;
DROP INDEX workflow_sessions_exclusive_idx;
ALTER TABLE workflow_sessions ALTER COLUMN worker_id SET NOT NULL;
ALTER TABLE workflow_sessions DROP COLUMN install_command_id, DROP COLUMN install_payload, DROP COLUMN stop_attempts, DROP COLUMN batch_position, DROP COLUMN health_command_id, DROP COLUMN warm_checked_at, DROP COLUMN warm_since, DROP COLUMN capture_kind, DROP COLUMN dispatch_payload, DROP COLUMN rolling_state;
CREATE UNIQUE INDEX workflow_sessions_exclusive_idx ON workflow_sessions(profile_id) WHERE state IN ('queued','running','cancel_requested');
ALTER TABLE workflow_runs DROP COLUMN warm_pool_per_key, DROP COLUMN rolling_parallel;
