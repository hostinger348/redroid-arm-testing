-- +goose Up
ALTER TABLE licenses
    ADD COLUMN approved_machine_key bytea,
    ADD COLUMN machine_binding_id uuid,
    ADD COLUMN machine_transferred boolean NOT NULL DEFAULT false,
    ADD CONSTRAINT licenses_machine_binding_shape CHECK (
        (approved_machine_key IS NULL OR
            (source = 'control-plane' AND octet_length(approved_machine_key) = 65))
        AND (machine_binding_id IS NULL OR approved_machine_key IS NOT NULL)
        AND (NOT machine_transferred OR approved_machine_key IS NOT NULL)
    );

CREATE TABLE machine_challenges (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    expires_at timestamptz NOT NULL DEFAULT (now() + interval '5 minutes')
);
CREATE INDEX machine_challenges_expiry_idx ON machine_challenges (expires_at);

-- +goose Down
DROP TABLE machine_challenges;
ALTER TABLE licenses DROP CONSTRAINT licenses_machine_binding_shape,
    DROP COLUMN machine_transferred, DROP COLUMN machine_binding_id, DROP COLUMN approved_machine_key;
