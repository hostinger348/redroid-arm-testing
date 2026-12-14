-- +goose Up
-- TOTP factors for the administrator role. The secret is the RFC 6238 base32
-- shared secret and must stay readable so a login code can be verified, unlike
-- the one-way refresh/service-account hashes. At-rest encryption of this column
-- is deployment work for a hosted environment (the local listener is loopback).
ALTER TABLE users ADD COLUMN totp_secret text;
ALTER TABLE users ADD COLUMN totp_enabled boolean NOT NULL DEFAULT false;
ALTER TABLE users ADD COLUMN totp_confirmed_at timestamptz;

-- +goose Down
ALTER TABLE users DROP COLUMN totp_confirmed_at;
ALTER TABLE users DROP COLUMN totp_enabled;
ALTER TABLE users DROP COLUMN totp_secret;