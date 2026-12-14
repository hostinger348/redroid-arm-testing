-- +goose Up
ALTER TABLE licenses ADD COLUMN key_hash bytea;
ALTER TABLE licenses ADD CONSTRAINT licenses_key_hash_valid CHECK (
    key_hash IS NULL OR (source = 'control-plane' AND octet_length(key_hash) = 32)
);
CREATE UNIQUE INDEX licenses_key_hash_uidx ON licenses (key_hash) WHERE key_hash IS NOT NULL;

-- +goose Down
DROP INDEX licenses_key_hash_uidx;
ALTER TABLE licenses DROP COLUMN key_hash;
