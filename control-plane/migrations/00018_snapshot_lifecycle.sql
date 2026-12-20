-- +goose Up
ALTER TABLE backups ADD COLUMN snapshot_format text CHECK (snapshot_format='oci-data-v1');
ALTER TABLE backups ADD COLUMN compatibility jsonb;
ALTER TABLE backups ADD COLUMN artifact_uploaded boolean NOT NULL DEFAULT false;
ALTER TABLE backups ADD COLUMN expires_at timestamptz;
ALTER TABLE backups ADD COLUMN object_removed boolean NOT NULL DEFAULT false;
ALTER TABLE backups DROP CONSTRAINT backups_state_valid;
ALTER TABLE backups ADD CONSTRAINT backups_state_valid CHECK (state IN ('pending','running','completed','failed','deleting','deleted'));
CREATE TABLE snapshot_caches (
    backup_id uuid NOT NULL REFERENCES backups(id) ON DELETE CASCADE,
    worker_id uuid NOT NULL REFERENCES workers(id),
    command_id uuid REFERENCES worker_commands(id),
    cleaned boolean NOT NULL DEFAULT false,
    attempts integer NOT NULL DEFAULT 0,
    PRIMARY KEY (backup_id,worker_id)
);
CREATE INDEX snapshot_retention_idx ON backups(expires_at) WHERE snapshot_format IS NOT NULL AND state IN ('completed','failed','deleting');
ALTER TABLE profiles ADD COLUMN storage_worker_id uuid REFERENCES workers(id) ON DELETE SET NULL;
UPDATE profiles p SET storage_worker_id=(SELECT c.worker_id FROM worker_commands c WHERE c.payload->>'device_id'=p.id::text AND c.payload ? 'lease_id' AND c.type IN ('device.start','device.restart') AND c.state='succeeded' ORDER BY c.completed_at DESC NULLS LAST,c.id DESC LIMIT 1);

-- +goose Down
ALTER TABLE profiles DROP COLUMN storage_worker_id;
DROP INDEX snapshot_retention_idx;
DROP TABLE snapshot_caches;
ALTER TABLE backups DROP CONSTRAINT backups_state_valid;
ALTER TABLE backups ADD CONSTRAINT backups_state_valid CHECK (state IN ('pending','running','completed','failed'));
ALTER TABLE backups DROP COLUMN object_removed,DROP COLUMN expires_at,DROP COLUMN artifact_uploaded,DROP COLUMN compatibility,DROP COLUMN snapshot_format;
