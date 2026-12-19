-- +goose Up
CREATE TABLE profile_account_bindings (
    profile_id uuid PRIMARY KEY REFERENCES profiles(id) ON DELETE CASCADE,
    tenant_id uuid NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    account_id text NOT NULL CHECK (char_length(account_id) BETWEEN 1 AND 160),
    account_label text NOT NULL CHECK (char_length(account_label) BETWEEN 1 AND 160),
    bound_at timestamptz NOT NULL DEFAULT now(),
    bound_by uuid NOT NULL
);
CREATE INDEX profile_account_tenant_idx ON profile_account_bindings(tenant_id,account_id);

-- +goose Down
DROP TABLE profile_account_bindings;
