-- +goose Up
-- Notifies SDK servers on the change_logs channel with the environment_id
-- whenever a change_logs row is inserted. Postgres buffers pg_notify until the
-- enclosing transaction commits and deduplicates identical payloads within one
-- transaction, so rolled-back writes notify nobody.
-- +goose StatementBegin
CREATE FUNCTION notify_change_log() RETURNS trigger AS $$
BEGIN
    PERFORM pg_notify('change_logs', NEW.environment_id::text);
    RETURN NULL;
END;
$$ LANGUAGE plpgsql;
-- +goose StatementEnd

CREATE TRIGGER change_logs_notify
AFTER INSERT ON change_logs
FOR EACH ROW
EXECUTE FUNCTION notify_change_log();

-- +goose Down
DROP TRIGGER change_logs_notify ON change_logs;
DROP FUNCTION notify_change_log();
