-- +goose Up
ALTER TABLE backups ADD COLUMN sha256 text;

-- +goose Down
ALTER TABLE backups DROP COLUMN sha256;