-- +goose Up
-- Policy history is an audit trail: extend the append-only enforcement that
-- already protects audit_entries (migration 00004).
CREATE TRIGGER environment_policy_history_no_update_delete
    BEFORE UPDATE OR DELETE ON environment_policy_history
    FOR EACH ROW EXECUTE FUNCTION forbid_audit_mutation();

CREATE TRIGGER environment_policy_history_no_truncate
    BEFORE TRUNCATE ON environment_policy_history
    FOR EACH STATEMENT EXECUTE FUNCTION forbid_audit_mutation();

-- +goose Down
DROP TRIGGER IF EXISTS environment_policy_history_no_truncate ON environment_policy_history;
DROP TRIGGER IF EXISTS environment_policy_history_no_update_delete ON environment_policy_history;