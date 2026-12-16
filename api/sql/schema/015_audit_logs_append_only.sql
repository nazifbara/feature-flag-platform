-- +goose Up
-- Keeps the audit log append-only: entries record what happened and may not be
-- rewritten or removed. TRUNCATE is left allowed so test resets keep working.
-- +goose StatementBegin
CREATE FUNCTION forbid_audit_log_mutation() RETURNS trigger AS $$
BEGIN
    RAISE EXCEPTION 'audit_logs is append-only: % is not allowed', TG_OP
        USING ERRCODE = 'restrict_violation';
END;
$$ LANGUAGE plpgsql;
-- +goose StatementEnd

CREATE TRIGGER audit_logs_append_only
BEFORE UPDATE OR DELETE ON audit_logs
FOR EACH STATEMENT
EXECUTE FUNCTION forbid_audit_log_mutation();

-- +goose Down
DROP TRIGGER audit_logs_append_only ON audit_logs;
DROP FUNCTION forbid_audit_log_mutation();
