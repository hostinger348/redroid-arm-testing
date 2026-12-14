-- +goose Up
-- Runtime inventory: global worker nodes, tenant-owned Android profiles, and
-- time-bounded leases that reserve a profile to a worker.

CREATE TABLE workers (
    id                uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    name              text        NOT NULL,
    endpoint          text        NOT NULL,
    status            text        NOT NULL DEFAULT 'offline',
    capacity_profiles integer     NOT NULL DEFAULT 0,
    active_profiles   integer     NOT NULL DEFAULT 0,
    drain_requested_at timestamptz,
    last_heartbeat_at timestamptz,
    created_at        timestamptz NOT NULL DEFAULT now(),
    updated_at        timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT workers_name_length CHECK (char_length(name) BETWEEN 1 AND 120),
    CONSTRAINT workers_endpoint_length CHECK (char_length(endpoint) BETWEEN 1 AND 500),
    CONSTRAINT workers_status_valid CHECK (status IN ('online', 'offline', 'draining', 'disabled')),
    CONSTRAINT workers_capacity_non_negative CHECK (capacity_profiles >= 0),
    CONSTRAINT workers_active_within_capacity CHECK (active_profiles >= 0 AND active_profiles <= capacity_profiles)
);

CREATE UNIQUE INDEX workers_name_uidx ON workers (name);

CREATE TABLE profiles (
    id                uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id         uuid        NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    name              text        NOT NULL,
    state             text        NOT NULL DEFAULT 'stopped',
    android_version   integer,
    execution_backend text        NOT NULL DEFAULT 'redroid-arm',
    identity          jsonb       NOT NULL DEFAULT '{}'::jsonb,
    created_at        timestamptz NOT NULL DEFAULT now(),
    updated_at        timestamptz NOT NULL DEFAULT now(),
    destroyed_at      timestamptz,
    CONSTRAINT profiles_name_length CHECK (char_length(name) BETWEEN 1 AND 120),
    CONSTRAINT profiles_state_valid CHECK (state IN
        ('provisioning', 'stopped', 'starting', 'running', 'stopping', 'failed', 'destroyed')),
    CONSTRAINT profiles_android_version_valid CHECK (android_version IS NULL OR android_version BETWEEN 8 AND 16),
    CONSTRAINT profiles_backend_valid CHECK (execution_backend IN ('redroid-arm', 'docker-android')),
    CONSTRAINT profiles_identity_object CHECK (jsonb_typeof(identity) = 'object')
);

-- Destroyed profiles keep their name for audit, but the name becomes reusable.
CREATE UNIQUE INDEX profiles_tenant_name_uidx ON profiles (tenant_id, name)
    WHERE state <> 'destroyed';
CREATE INDEX profiles_tenant_state_idx ON profiles (tenant_id, state);

CREATE TABLE leases (
    id           uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id    uuid        NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    profile_id   uuid        NOT NULL REFERENCES profiles (id) ON DELETE CASCADE,
    worker_id    uuid        REFERENCES workers (id) ON DELETE SET NULL,
    scope        text        NOT NULL DEFAULT 'exclusive',
    state        text        NOT NULL DEFAULT 'active',
    starts_at    timestamptz NOT NULL DEFAULT now(),
    expires_at   timestamptz NOT NULL,
    released_at  timestamptz,
    created_at   timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT leases_scope_valid CHECK (scope IN ('exclusive', 'shared', 'batch')),
    CONSTRAINT leases_state_valid CHECK (state IN ('active', 'released', 'expired')),
    CONSTRAINT leases_window_valid CHECK (expires_at > starts_at)
);

-- The device lease lock: a profile may hold at most one active lease.
CREATE UNIQUE INDEX leases_active_profile_uidx ON leases (profile_id) WHERE state = 'active';
CREATE INDEX leases_tenant_state_idx ON leases (tenant_id, state);

CREATE TRIGGER workers_set_updated_at BEFORE UPDATE ON workers
    FOR EACH ROW EXECUTE FUNCTION set_updated_at();
CREATE TRIGGER profiles_set_updated_at BEFORE UPDATE ON profiles
    FOR EACH ROW EXECUTE FUNCTION set_updated_at();

-- +goose Down
DROP TABLE IF EXISTS leases;
DROP TABLE IF EXISTS profiles;
DROP TABLE IF EXISTS workers;
