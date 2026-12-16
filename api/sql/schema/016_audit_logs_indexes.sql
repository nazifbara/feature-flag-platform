-- +goose Up
-- Serves ListAuditLogs's newest-first ordering, keyset cursor and time range
-- without sorting the table.
CREATE INDEX audit_logs_created_at_id_idx
    ON audit_logs (created_at DESC, id DESC);

-- Serves flag-scoped history queries without scanning unrelated entries.
CREATE INDEX audit_logs_flag_id_created_at_id_idx
    ON audit_logs (flag_id, created_at DESC, id DESC)
    WHERE flag_id IS NOT NULL;

-- Serves actor-scoped history queries without scanning unrelated entries.
CREATE INDEX audit_logs_actor_id_created_at_id_idx
    ON audit_logs (actor_id, created_at DESC, id DESC);

-- +goose Down
DROP INDEX audit_logs_actor_id_created_at_id_idx;
DROP INDEX audit_logs_flag_id_created_at_id_idx;
DROP INDEX audit_logs_created_at_id_idx;
