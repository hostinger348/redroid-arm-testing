-- +goose Up
ALTER TABLE profiles ADD COLUMN purpose text NOT NULL DEFAULT 'general' CHECK (purpose IN ('general','app_testing','account_management'));
ALTER TABLE profiles ADD COLUMN capabilities text[] NOT NULL DEFAULT ARRAY[]::text[];

CREATE TABLE workflow_runs (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id uuid NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    created_by uuid NOT NULL,
    name text NOT NULL,
    state text NOT NULL DEFAULT 'queued' CHECK (state IN ('queued','running','passed','failed','cancelled')),
    created_at timestamptz NOT NULL DEFAULT now(),
    completed_at timestamptz
);
CREATE INDEX workflow_runs_tenant_idx ON workflow_runs(tenant_id,created_at DESC);

CREATE TABLE workflow_sessions (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    run_id uuid NOT NULL REFERENCES workflow_runs(id) ON DELETE CASCADE,
    profile_id uuid NOT NULL REFERENCES profiles(id) ON DELETE CASCADE,
    worker_id uuid NOT NULL REFERENCES workers(id),
    command_id uuid UNIQUE REFERENCES worker_commands(id),
    state text NOT NULL DEFAULT 'queued' CHECK (state IN ('queued','running','cancel_requested','passed','failed','cancelled')),
    workflow jsonb NOT NULL,
    evidence_mode text NOT NULL CHECK (evidence_mode IN ('logs-only','assigned-capture','failure-capture')),
    result jsonb,
    created_at timestamptz NOT NULL DEFAULT now(),
    completed_at timestamptz
);
CREATE UNIQUE INDEX workflow_sessions_exclusive_idx ON workflow_sessions(profile_id) WHERE state IN ('queued','running','cancel_requested');
CREATE INDEX workflow_sessions_run_idx ON workflow_sessions(run_id);

CREATE TABLE workflow_artifacts (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    run_id uuid NOT NULL REFERENCES workflow_runs(id) ON DELETE CASCADE,
    session_id uuid REFERENCES workflow_sessions(id) ON DELETE CASCADE,
    name text NOT NULL,
    content_type text NOT NULL,
    content bytea,
    storage_key text,
    size_bytes bigint NOT NULL CHECK (size_bytes >= 0),
    sha256 text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    UNIQUE NULLS NOT DISTINCT (run_id,session_id,name),
    CHECK ((content IS NOT NULL) <> (storage_key IS NOT NULL))
);

-- +goose Down
DROP TABLE workflow_artifacts;
DROP TABLE workflow_sessions;
DROP TABLE workflow_runs;
ALTER TABLE profiles DROP COLUMN capabilities;
ALTER TABLE profiles DROP COLUMN purpose;
