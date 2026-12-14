-- +goose Up
-- Worker enrollment (one-time bootstrap code + issued mTLS identity), the
-- worker command queue for agent dispatch, and per-profile backup jobs.

CREATE TABLE worker_enrollments (
    id                uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    code_hash         text        NOT NULL,
    name              text        NOT NULL,
    capacity_profiles integer     NOT NULL DEFAULT 0,
    created_by        uuid        REFERENCES users (id) ON DELETE SET NULL,
    expires_at        timestamptz NOT NULL,
    used_at           timestamptz,
    worker_id         uuid        REFERENCES workers (id) ON DELETE SET NULL,
    created_at        timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT worker_enrollments_name_length CHECK (char_length(name) BETWEEN 1 AND 120),
    CONSTRAINT worker_enrollments_capacity_non_negative CHECK (capacity_profiles >= 0),
    CONSTRAINT worker_enrollments_window_valid CHECK (expires_at > created_at)
);

CREATE UNIQUE INDEX worker_enrollments_code_hash_uidx ON worker_enrollments (code_hash);
CREATE INDEX worker_enrollments_pending_idx ON worker_enrollments (used_at) WHERE used_at IS NULL;

-- The worker's mTLS identity and reported capability surface. Only the
-- certificate fingerprint is stored; the worker's private key never leaves
-- the worker host.
ALTER TABLE workers ADD COLUMN enrolled_at timestamptz;
ALTER TABLE workers ADD COLUMN certificate_sha256 text;
ALTER TABLE workers ADD COLUMN capabilities jsonb NOT NULL DEFAULT '{}'::jsonb;
ALTER TABLE workers ADD COLUMN agent_version text;
ALTER TABLE workers ADD COLUMN architecture text;
ALTER TABLE workers ADD CONSTRAINT workers_capabilities_object CHECK (jsonb_typeof(capabilities) = 'object');

-- A worker may be pull-only (no inbound push endpoint) during Phase 5, so a
-- zero-length endpoint is now permitted.
ALTER TABLE workers DROP CONSTRAINT workers_endpoint_length;
ALTER TABLE workers ADD CONSTRAINT workers_endpoint_length CHECK (char_length(endpoint) BETWEEN 0 AND 500);

CREATE TABLE worker_commands (
    id            uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    worker_id     uuid        NOT NULL REFERENCES workers (id) ON DELETE CASCADE,
    type          text        NOT NULL,
    payload       jsonb       NOT NULL DEFAULT '{}'::jsonb,
    state         text        NOT NULL DEFAULT 'pending',
    dispatches    integer     NOT NULL DEFAULT 0,
    result        jsonb,
    last_error    text,
    created_at    timestamptz NOT NULL DEFAULT now(),
    dispatched_at timestamptz,
    completed_at  timestamptz,
    CONSTRAINT worker_commands_type_length CHECK (char_length(type) BETWEEN 1 AND 120),
    CONSTRAINT worker_commands_state_valid CHECK (state IN ('pending', 'dispatched', 'succeeded', 'failed', 'expired')),
    CONSTRAINT worker_commands_payload_object CHECK (jsonb_typeof(payload) = 'object')
);

CREATE INDEX worker_commands_worker_state_idx ON worker_commands (worker_id, state);

CREATE TABLE backups (
    id           uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id    uuid        NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    profile_id   uuid        NOT NULL REFERENCES profiles (id) ON DELETE CASCADE,
    worker_id    uuid        REFERENCES workers (id) ON DELETE SET NULL,
    command_id   uuid        REFERENCES worker_commands (id) ON DELETE SET NULL,
    state        text        NOT NULL DEFAULT 'pending',
    marker       text        NOT NULL,
    storage_ref  text,
    size_bytes   bigint      NOT NULL DEFAULT 0,
    created_at   timestamptz NOT NULL DEFAULT now(),
    completed_at timestamptz,
    CONSTRAINT backups_state_valid CHECK (state IN ('pending', 'running', 'completed', 'failed')),
    CONSTRAINT backups_marker_length CHECK (char_length(marker) BETWEEN 16 AND 128),
    CONSTRAINT backups_size_non_negative CHECK (size_bytes >= 0)
);

CREATE INDEX backups_profile_created_idx ON backups (tenant_id, profile_id, created_at);

-- A restore takes a completed backup and re-materialises it on a worker. The
-- marker stored here must match what the worker reports after the volume is
-- restored.
CREATE TABLE restores (
    id           uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id    uuid        NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    profile_id   uuid        NOT NULL REFERENCES profiles (id) ON DELETE CASCADE,
    backup_id    uuid        NOT NULL REFERENCES backups (id) ON DELETE CASCADE,
    worker_id    uuid        REFERENCES workers (id) ON DELETE SET NULL,
    command_id   uuid        REFERENCES worker_commands (id) ON DELETE SET NULL,
    state        text        NOT NULL DEFAULT 'pending',
    marker       text        NOT NULL,
    created_at   timestamptz NOT NULL DEFAULT now(),
    completed_at timestamptz,
    CONSTRAINT restores_state_valid CHECK (state IN ('pending', 'running', 'completed', 'failed')),
    CONSTRAINT restores_marker_length CHECK (char_length(marker) BETWEEN 16 AND 128)
);

CREATE INDEX restores_profile_created_idx ON restores (tenant_id, profile_id, created_at);

-- +goose Down
DROP TABLE IF EXISTS restores;
DROP TABLE IF EXISTS backups;
DROP TABLE IF EXISTS worker_commands;
ALTER TABLE workers DROP CONSTRAINT IF EXISTS workers_endpoint_length;
ALTER TABLE workers ADD CONSTRAINT workers_endpoint_length CHECK (char_length(endpoint) BETWEEN 1 AND 500);
ALTER TABLE workers DROP CONSTRAINT IF EXISTS workers_capabilities_object;
ALTER TABLE workers DROP COLUMN IF EXISTS architecture;
ALTER TABLE workers DROP COLUMN IF EXISTS agent_version;
ALTER TABLE workers DROP COLUMN IF EXISTS capabilities;
ALTER TABLE workers DROP COLUMN IF EXISTS certificate_sha256;
ALTER TABLE workers DROP COLUMN IF EXISTS enrolled_at;
DROP TABLE IF EXISTS worker_enrollments;