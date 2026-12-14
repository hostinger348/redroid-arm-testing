-- +goose Up
ALTER TABLE profiles ADD CONSTRAINT profiles_tenant_id_unique UNIQUE (tenant_id, id);
ALTER TABLE leases
    ADD CONSTRAINT leases_profile_tenant_fk FOREIGN KEY (tenant_id, profile_id)
    REFERENCES profiles (tenant_id, id) ON DELETE CASCADE;
ALTER TABLE usage_events
    ADD CONSTRAINT usage_profile_tenant_fk FOREIGN KEY (tenant_id, profile_id)
    REFERENCES profiles (tenant_id, id) ON DELETE SET NULL (profile_id);

-- Identity values are allocated before this trigger runs. Replace the value
-- under a per-tenant transaction lock so a cursor cannot skip a late commit.
-- +goose StatementBegin
CREATE FUNCTION order_tenant_event() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    PERFORM pg_advisory_xact_lock(hashtextextended('events:' || NEW.tenant_id::text, 0));
    NEW.seq := nextval(pg_get_serial_sequence('public.events', 'seq'));
    RETURN NEW;
END;
$$;
-- +goose StatementEnd
CREATE TRIGGER events_commit_order BEFORE INSERT ON events
    FOR EACH ROW EXECUTE FUNCTION order_tenant_event();

-- +goose Down
DROP TRIGGER events_commit_order ON events;
DROP FUNCTION order_tenant_event();
ALTER TABLE usage_events DROP CONSTRAINT usage_profile_tenant_fk;
ALTER TABLE leases DROP CONSTRAINT leases_profile_tenant_fk;
ALTER TABLE profiles DROP CONSTRAINT profiles_tenant_id_unique;
