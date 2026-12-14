-- +goose Up
-- Session issuance, service-account credentials, the replayable event log,
-- and request idempotency records.

CREATE TABLE refresh_tokens (
    id           uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    family_id    uuid        NOT NULL,
    user_id      uuid        NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    tenant_id    uuid        NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    token_hash   text        NOT NULL,
    issued_at    timestamptz NOT NULL DEFAULT now(),
    expires_at   timestamptz NOT NULL,
    rotated_at   timestamptz,
    revoked_at   timestamptz,
    replaced_by  uuid        REFERENCES refresh_tokens (id) ON DELETE SET NULL,
    user_agent   text        NOT NULL DEFAULT '',
    ip           inet,
    CONSTRAINT refresh_tokens_window_valid CHECK (expires_at > issued_at)
);

CREATE INDEX refresh_tokens_user_active_idx ON refresh_tokens (user_id) WHERE revoked_at IS NULL;
CREATE INDEX refresh_tokens_family_idx ON refresh_tokens (family_id);
CREATE INDEX refresh_tokens_expiry_idx ON refresh_tokens (expires_at);

CREATE TABLE revoked_access_tokens (
    jti         uuid        PRIMARY KEY,
    user_id     uuid        REFERENCES users (id) ON DELETE SET NULL,
    tenant_id   uuid        REFERENCES tenants (id) ON DELETE SET NULL,
    expires_at  timestamptz NOT NULL,
    revoked_at  timestamptz NOT NULL DEFAULT now(),
    reason      text        NOT NULL DEFAULT 'logout',
    CONSTRAINT revoked_access_tokens_reason_length CHECK (char_length(reason) BETWEEN 1 AND 120)
);

CREATE INDEX revoked_access_tokens_expiry_idx ON revoked_access_tokens (expires_at);

CREATE TABLE service_accounts (
    id                    uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id             uuid        NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    name                  text        NOT NULL,
    description           text        NOT NULL DEFAULT '',
    scopes                text[]      NOT NULL,
    status                text        NOT NULL DEFAULT 'active',
    rate_limit_per_minute integer     NOT NULL DEFAULT 100,
    created_by            uuid        REFERENCES users (id) ON DELETE SET NULL,
    created_at            timestamptz NOT NULL DEFAULT now(),
    updated_at            timestamptz NOT NULL DEFAULT now(),
    last_used_at          timestamptz,
    CONSTRAINT service_accounts_name_length CHECK (char_length(name) BETWEEN 1 AND 120),
    CONSTRAINT service_accounts_description_length CHECK (char_length(description) <= 500),
    CONSTRAINT service_accounts_scopes_present CHECK (cardinality(scopes) >= 1),
    CONSTRAINT service_accounts_status_valid CHECK (status IN ('active', 'revoked')),
    CONSTRAINT service_accounts_rate_limit_valid CHECK (rate_limit_per_minute BETWEEN 1 AND 100000)
);

CREATE UNIQUE INDEX service_accounts_tenant_name_uidx ON service_accounts (tenant_id, name);

CREATE TABLE service_account_keys (
    id                 uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    service_account_id uuid        NOT NULL REFERENCES service_accounts (id) ON DELETE CASCADE,
    secret_hash        text        NOT NULL,
    created_at         timestamptz NOT NULL DEFAULT now(),
    expires_at         timestamptz NOT NULL,
    grace_until        timestamptz,
    revoked_at         timestamptz,
    last_used_at       timestamptz,
    CONSTRAINT service_account_keys_window_valid CHECK (expires_at > created_at)
);

CREATE INDEX service_account_keys_account_idx ON service_account_keys (service_account_id);

CREATE TABLE events (
    seq        bigint      GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    tenant_id  uuid        NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    type       text        NOT NULL,
    payload    jsonb       NOT NULL DEFAULT '{}'::jsonb,
    created_at timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT events_type_length CHECK (char_length(type) BETWEEN 1 AND 120),
    CONSTRAINT events_payload_object CHECK (jsonb_typeof(payload) = 'object')
);

CREATE INDEX events_tenant_seq_idx ON events (tenant_id, seq);

CREATE TABLE idempotency_keys (
    tenant_id     uuid        NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    key           text        NOT NULL,
    method        text        NOT NULL,
    path          text        NOT NULL,
    request_hash  text        NOT NULL,
    status_code   integer,
    response_body jsonb,
    resource_id   text        NOT NULL DEFAULT '',
    created_at    timestamptz NOT NULL DEFAULT now(),
    expires_at    timestamptz NOT NULL,
    PRIMARY KEY (tenant_id, key),
    CONSTRAINT idempotency_keys_key_length CHECK (char_length(key) BETWEEN 8 AND 200),
    CONSTRAINT idempotency_keys_expiry_valid CHECK (expires_at > created_at)
);

CREATE INDEX idempotency_keys_expiry_idx ON idempotency_keys (expires_at);

CREATE TRIGGER service_accounts_set_updated_at BEFORE UPDATE ON service_accounts
    FOR EACH ROW EXECUTE FUNCTION set_updated_at();

-- +goose Down
DROP TABLE IF EXISTS idempotency_keys;
DROP TABLE IF EXISTS events;
DROP TABLE IF EXISTS service_account_keys;
DROP TABLE IF EXISTS service_accounts;
DROP TABLE IF EXISTS revoked_access_tokens;
DROP TABLE IF EXISTS refresh_tokens;
