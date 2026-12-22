-- +goose Up
ALTER TABLE users ADD COLUMN totp_recovery_hashes jsonb NOT NULL DEFAULT '[]'::jsonb;

-- +goose Down
ALTER TABLE users DROP COLUMN totp_recovery_hashes;