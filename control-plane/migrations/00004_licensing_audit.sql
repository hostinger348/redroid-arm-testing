-- +goose Up
-- Licensing mirror, usage metering, and the append-only audit trail.
-- Phase 1 Firestore remains the provisioning authority until the Phase 3 cut-over;
-- this table is the control-plane foundation those workflows migrate into.

CREATE TABLE licenses (
    id                    uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id             uuid        NOT NULL REFERENCES tenants (id) ON DELETE RESTRICT,
    customer_firebase_uid text        NOT NULL,
    product               text        NOT NULL,
    environment           text        NOT NULL,
    status                text        NOT NULL DEFAULT 'issued',
    revision              integer     NOT NULL DEFAULT 1,
    expires_at            timestamptz NOT NULL,
    limits                jsonb       NOT NULL DEFAULT '{}'::jsonb,
    signed_grant          text,
    key_id                text,
    source                text        NOT NULL DEFAULT 'local-issuer',
    revoked_at            timestamptz,
    created_at            timestamptz NOT NULL DEFAULT now(),
    updated_at            timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT licenses_customer_uid_length CHECK (char_length(customer_firebase_uid) BETWEEN 1 AND 128),
    CONSTRAINT licenses_product_valid CHECK (product IN ('zelodroid-client', 'zelodroid-admin')),
    CONSTRAINT licenses_environment_valid CHECK (environment IN ('staging', 'production')),
    CONSTRAINT licenses_status_valid CHECK (status IN ('issued', 'suspended', 'revoked')),
    CONSTRAINT licenses_revision_positive CHECK (revision > 0),
    CONSTRAINT licenses_limits_object CHECK (jsonb_typeof(limits) = 'object'),
    CONSTRAINT licenses_source_valid CHECK (source IN ('local-issuer', 'control-plane')),
    CONSTRAINT licenses_revocation_consistent CHECK ((status = 'revoked') = (revoked_at IS NOT NULL))
);

CREATE INDEX licenses_tenant_status_idx ON licenses (tenant_id, status);
CREATE INDEX licenses_customer_idx ON licenses (customer_firebase_uid);

CREATE TABLE usage_events (
    id          bigint       GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    tenant_id   uuid         NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    profile_id  uuid         REFERENCES profiles (id) ON DELETE SET NULL,
    kind        text         NOT NULL,
    quantity    numeric(14, 3) NOT NULL,
    unit        text         NOT NULL,
    occurred_at timestamptz  NOT NULL DEFAULT now(),
    metadata    jsonb        NOT NULL DEFAULT '{}'::jsonb,
    CONSTRAINT usage_events_kind_length CHECK (char_length(kind) BETWEEN 1 AND 64),
    CONSTRAINT usage_events_unit_length CHECK (char_length(unit) BETWEEN 1 AND 32),
    CONSTRAINT usage_events_quantity_positive CHECK (quantity > 0),
    CONSTRAINT usage_events_metadata_object CHECK (jsonb_typeof(metadata) = 'object')
);

CREATE INDEX usage_events_tenant_time_idx ON usage_events (tenant_id, occurred_at DESC);
CREATE INDEX usage_events_tenant_kind_time_idx ON usage_events (tenant_id, kind, occurred_at DESC);

CREATE TABLE audit_entries (
    id          bigint       GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    tenant_id   uuid         REFERENCES tenants (id) ON DELETE SET NULL,
    actor_type  text         NOT NULL,
    actor_id    text         NOT NULL DEFAULT '',
    action      text         NOT NULL,
    target_type text         NOT NULL DEFAULT '',
    target_id   text         NOT NULL DEFAULT '',
    request_id  text         NOT NULL DEFAULT '',
    ip          inet,
    user_agent  text         NOT NULL DEFAULT '',
    status_code integer,
    metadata    jsonb        NOT NULL DEFAULT '{}'::jsonb,
    created_at  timestamptz  NOT NULL DEFAULT now(),
    CONSTRAINT audit_entries_actor_type_valid CHECK (actor_type IN ('user', 'service_account', 'system', 'anonymous')),
    CONSTRAINT audit_entries_action_length CHECK (char_length(action) BETWEEN 1 AND 120),
    CONSTRAINT audit_entries_metadata_object CHECK (jsonb_typeof(metadata) = 'object')
);

CREATE INDEX audit_entries_tenant_time_idx ON audit_entries (tenant_id, created_at DESC);
CREATE INDEX audit_entries_actor_idx ON audit_entries (actor_type, actor_id, created_at DESC);
CREATE INDEX audit_entries_action_time_idx ON audit_entries (action, created_at DESC);

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION forbid_audit_mutation()
RETURNS trigger
LANGUAGE plpgsql
AS $$
BEGIN
    RAISE EXCEPTION 'audit_entries is append-only (attempted %)', TG_OP;
END;
$$;
-- +goose StatementEnd

CREATE TRIGGER audit_entries_no_update_delete
    BEFORE UPDATE OR DELETE ON audit_entries
    FOR EACH ROW EXECUTE FUNCTION forbid_audit_mutation();
CREATE TRIGGER audit_entries_no_truncate
    BEFORE TRUNCATE ON audit_entries
    FOR EACH STATEMENT EXECUTE FUNCTION forbid_audit_mutation();

CREATE TRIGGER licenses_set_updated_at BEFORE UPDATE ON licenses
    FOR EACH ROW EXECUTE FUNCTION set_updated_at();

-- +goose Down
DROP TRIGGER IF EXISTS licenses_set_updated_at ON licenses;
DROP TRIGGER IF EXISTS audit_entries_no_truncate ON audit_entries;
DROP TRIGGER IF EXISTS audit_entries_no_update_delete ON audit_entries;
DROP FUNCTION IF EXISTS forbid_audit_mutation();
DROP TABLE IF EXISTS audit_entries;
DROP TABLE IF EXISTS usage_events;
DROP TABLE IF EXISTS licenses;
