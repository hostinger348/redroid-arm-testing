-- +goose Up
ALTER TABLE worker_enrollments ADD COLUMN tenant_id uuid REFERENCES tenants(id) ON DELETE CASCADE;
ALTER TABLE workers ADD COLUMN tenant_id uuid REFERENCES tenants(id) ON DELETE SET NULL;
UPDATE worker_enrollments e SET tenant_id=m.tenant_id FROM (SELECT user_id,(array_agg(tenant_id))[1] AS tenant_id FROM memberships GROUP BY user_id HAVING count(*)=1) m WHERE e.created_by=m.user_id;
UPDATE workers w SET tenant_id=e.tenant_id FROM worker_enrollments e WHERE e.worker_id=w.id AND e.tenant_id IS NOT NULL;
CREATE TABLE provider_connections (
    tenant_id uuid PRIMARY KEY REFERENCES tenants(id) ON DELETE CASCADE,
    repository text NOT NULL,
    workflow text NOT NULL,
    git_ref text NOT NULL,
    enabled boolean NOT NULL DEFAULT false,
    updated_at timestamptz NOT NULL DEFAULT now()
);
CREATE TABLE provider_sessions (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id uuid NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    profile_id uuid NOT NULL REFERENCES profiles(id) ON DELETE CASCADE,
    created_by uuid NOT NULL REFERENCES users(id),
    repository text NOT NULL,
    workflow text NOT NULL,
    git_ref text NOT NULL,
    status text NOT NULL DEFAULT 'pending' CHECK(status IN ('pending','dispatching','dispatched','claimed','starting','running','checkpointing','stopping','cleanup','completed','failed','orphaned')),
    run_id bigint UNIQUE CHECK(run_id>0),
    enrollment_id uuid UNIQUE REFERENCES worker_enrollments(id),
    worker_id uuid UNIQUE REFERENCES workers(id),
    restore_backup_id uuid REFERENCES backups(id),
    checkpoint_id uuid REFERENCES backups(id),
    accepted_at timestamptz,
    warning_at timestamptz,
    expires_at timestamptz,
    cleanup_deadline timestamptz,
    usage_minutes integer NOT NULL DEFAULT 0 CHECK(usage_minutes BETWEEN 0 AND 15),
    cancel_requested boolean NOT NULL DEFAULT false,
    last_error text,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    completed_at timestamptz
);
CREATE UNIQUE INDEX provider_sessions_active_profile_idx ON provider_sessions(profile_id) WHERE status NOT IN ('completed','failed');
CREATE INDEX provider_sessions_tenant_idx ON provider_sessions(tenant_id,created_at DESC);
-- +goose Down
DROP TABLE provider_sessions;
DROP TABLE provider_connections;
ALTER TABLE workers DROP COLUMN tenant_id;
ALTER TABLE worker_enrollments DROP COLUMN tenant_id;
