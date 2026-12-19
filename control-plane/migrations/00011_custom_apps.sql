-- +goose Up
CREATE TABLE custom_apps (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id uuid NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    uploaded_by uuid NOT NULL,
    uploader_kind text NOT NULL,
    package_name text NOT NULL,
    display_name text NOT NULL,
    version text NOT NULL,
    min_android integer NOT NULL,
    signature_sha256 text NOT NULL,
    file_sha256 text NOT NULL,
    file_size_bytes bigint NOT NULL,
    apk bytea NOT NULL,
    uploaded_at timestamptz NOT NULL DEFAULT now(),
    CHECK (file_size_bytes > 0 AND file_size_bytes = octet_length(apk)),
    UNIQUE (tenant_id, package_name, version, signature_sha256)
);
CREATE INDEX custom_apps_tenant_idx ON custom_apps(tenant_id, uploaded_at);

-- +goose Down
DROP TABLE custom_apps;
