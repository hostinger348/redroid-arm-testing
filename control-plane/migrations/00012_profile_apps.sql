-- +goose Up
CREATE TABLE profile_apps (
    profile_id uuid NOT NULL REFERENCES profiles(id) ON DELETE CASCADE,
    package_name text NOT NULL,
    app_id text,
    version text,
    source text NOT NULL CHECK (source IN ('custom_upload', 'catalog', 'unknown')),
    state text NOT NULL CHECK (state IN ('installed', 'uninstalled')),
    installed_at timestamptz,
    updated_at timestamptz NOT NULL,
    command_id uuid NOT NULL REFERENCES worker_commands(id) ON DELETE CASCADE,
    PRIMARY KEY(profile_id, package_name)
);

-- +goose Down
DROP TABLE profile_apps;
