-- name: AuditLogFlagCreated :exec
-- Logs a new flag once, as made by the actor in the call, whatever
-- environments there are. The settings it starts with are logged apart, by
-- AuditLogSettingsCreatedForFlag.
INSERT INTO audit_logs (
    id,
    actor_type,
    actor_id,
    request_id,
    flag_id,
    flag_key,
    action,
    created_at
)
SELECT
    gen_random_uuid(),
    sqlc.arg('actor_type'),
    sqlc.arg('actor_id'),
    sqlc.arg('request_id'),
    f.id,
    f.key,
    'flag-created',
    clock_timestamp()
FROM flags AS f
WHERE f.id = sqlc.arg('flag_id');

-- name: AuditLogSettingsCreatedForFlag :exec
-- Logs the setting a new flag starts with in every environment, as created by
-- the actor in the call. It reads the settings, so it runs after
-- CreateSettingsForFlag. The clock is read once so all the entries for one flag
-- share a created_at.
WITH now AS (SELECT clock_timestamp() AS ts)

INSERT INTO audit_logs (
    id,
    actor_type,
    actor_id,
    request_id,
    environment_id,
    environment_name,
    flag_id,
    flag_key,
    setting_new_enabled,
    setting_new_fallthrough,
    action,
    created_at
)
SELECT
    gen_random_uuid(),
    sqlc.arg('actor_type'),
    sqlc.arg('actor_id'),
    sqlc.arg('request_id'),
    e.id,
    e.name,
    f.id,
    f.key,
    fs.enabled,
    fs.fallthrough,
    'setting-created',
    now.ts
FROM flag_settings AS fs
INNER JOIN environments AS e ON fs.environment_id = e.id
INNER JOIN flags AS f ON fs.flag_id = f.id
CROSS JOIN now
WHERE fs.flag_id = sqlc.arg('flag_id');

-- name: AuditLogFlagUpdated :exec
-- Logs a flag's new key once, next to the key it replaced, as made by the
-- actor in the call. It reads the new key, so it runs after the flag is
-- updated; the old key is gone by then, so it's passed in.
INSERT INTO audit_logs (
    id,
    actor_type,
    actor_id,
    request_id,
    flag_id,
    flag_key,
    flag_old_key,
    action,
    created_at
)
SELECT
    gen_random_uuid(),
    sqlc.arg('actor_type'),
    sqlc.arg('actor_id'),
    sqlc.arg('request_id'),
    f.id,
    f.key,
    sqlc.arg('old_key')::varchar,
    'flag-updated',
    clock_timestamp()
FROM flags AS f
WHERE f.id = sqlc.arg('flag_id');

-- name: AuditLogFlagDeleted :exec
-- Logs a flag's deletion once, as made by the actor in the call, whatever
-- environments there were. The flag is gone by then, so its id and key are
-- passed in. Its settings go with it without entries of their own.
INSERT INTO audit_logs (
    id,
    actor_type,
    actor_id,
    request_id,
    flag_id,
    flag_key,
    action,
    created_at
) VALUES (
    gen_random_uuid(),
    sqlc.arg('actor_type'),
    sqlc.arg('actor_id'),
    sqlc.arg('request_id'),
    sqlc.arg('flag_id')::uuid,
    sqlc.arg('flag_key')::varchar,
    'flag-deleted',
    clock_timestamp()
);

-- name: AuditLogFlagArchived :exec
-- Logs a flag's archiving once, as made by the actor in the call, whatever
-- environments there are. It reads the flag's key, which archiving leaves as
-- it was, and only logs a flag that is archived, so it runs after the flag is
-- archived and logs nothing for one that isn't.
INSERT INTO audit_logs (
    id,
    actor_type,
    actor_id,
    request_id,
    flag_id,
    flag_key,
    action,
    created_at
)
SELECT
    gen_random_uuid(),
    sqlc.arg('actor_type'),
    sqlc.arg('actor_id'),
    sqlc.arg('request_id'),
    f.id,
    f.key,
    'flag-archived',
    clock_timestamp()
FROM flags AS f
WHERE f.id = sqlc.arg('flag_id') AND f.archived;

-- name: AuditLogFlagUnarchived :exec
-- Logs a flag's unarchiving once, as made by the actor in the call, whatever
-- environments there are. It reads the flag's key, which unarchiving leaves as
-- it was, and only logs a flag that isn't archived, so it runs after the flag
-- is unarchived and logs nothing for one that's still archived.
INSERT INTO audit_logs (
    id,
    actor_type,
    actor_id,
    request_id,
    flag_id,
    flag_key,
    action,
    created_at
)
SELECT
    gen_random_uuid(),
    sqlc.arg('actor_type'),
    sqlc.arg('actor_id'),
    sqlc.arg('request_id'),
    f.id,
    f.key,
    'flag-unarchived',
    clock_timestamp()
FROM flags AS f
WHERE f.id = sqlc.arg('flag_id') AND NOT f.archived;

-- name: AuditLogEnvCreated :exec
-- Logs a new environment once, as made by the actor in the call, whatever
-- flags there are. The settings it starts with are logged apart, by
-- AuditLogSettingsCreatedForEnv.
INSERT INTO audit_logs (
    id,
    actor_type,
    actor_id,
    request_id,
    environment_id,
    environment_name,
    action,
    created_at
)
SELECT
    gen_random_uuid(),
    sqlc.arg('actor_type'),
    sqlc.arg('actor_id'),
    sqlc.arg('request_id'),
    e.id,
    e.name,
    'environment-created',
    clock_timestamp()
FROM environments AS e
WHERE e.id = sqlc.arg('environment_id');

-- name: AuditLogSettingsCreatedForEnv :exec
-- Logs the setting a new environment starts with for every flag, as created by
-- the actor in the call. It reads the settings, so it runs after
-- CreateSettingsForEnv. The clock is read once so all the entries for one
-- environment share a created_at.
WITH now AS (SELECT clock_timestamp() AS ts)

INSERT INTO audit_logs (
    id,
    actor_type,
    actor_id,
    request_id,
    environment_id,
    environment_name,
    flag_id,
    flag_key,
    setting_new_enabled,
    setting_new_fallthrough,
    action,
    created_at
)
SELECT
    gen_random_uuid(),
    sqlc.arg('actor_type'),
    sqlc.arg('actor_id'),
    sqlc.arg('request_id'),
    e.id,
    e.name,
    f.id,
    f.key,
    fs.enabled,
    fs.fallthrough,
    'setting-created',
    now.ts
FROM flag_settings AS fs
INNER JOIN environments AS e ON fs.environment_id = e.id
INNER JOIN flags AS f ON fs.flag_id = f.id
CROSS JOIN now
WHERE fs.environment_id = sqlc.arg('environment_id');

-- name: AuditLogEnvRenamed :exec
-- Logs an environment's rename once, next to the name it replaced, as made by
-- the actor in the call. It reads the new name, so it runs after the
-- environment is updated; the old name is gone by then, so it's passed in.
INSERT INTO audit_logs (
    id,
    actor_type,
    actor_id,
    request_id,
    environment_id,
    environment_old_name,
    environment_name,
    action,
    created_at
)
SELECT
    gen_random_uuid(),
    sqlc.arg('actor_type'),
    sqlc.arg('actor_id'),
    sqlc.arg('request_id'),
    e.id,
    sqlc.arg('old_name')::varchar,
    e.name,
    'environment-renamed',
    clock_timestamp()
FROM environments AS e
WHERE e.id = sqlc.arg('environment_id');

-- name: AuditLogEnvDeleted :exec
-- Logs an environment's deletion once, naming no flag, as made by the actor in
-- the call. The environment is gone by then, so its id and name are passed in.
-- Its settings and their rules go with it without entries of their own.
INSERT INTO audit_logs (
    id,
    actor_type,
    actor_id,
    request_id,
    environment_id,
    environment_name,
    action,
    created_at
) VALUES (
    gen_random_uuid(),
    sqlc.arg('actor_type'),
    sqlc.arg('actor_id'),
    sqlc.arg('request_id'),
    sqlc.arg('environment_id')::uuid,
    sqlc.arg('environment_name')::varchar,
    'environment-deleted',
    clock_timestamp()
);

-- name: AuditLogSettingUpdated :exec
-- Logs a setting's new values once, in its environment, next to the values
-- they replaced, as made by the actor in the call. It reads the new values,
-- so it runs after the setting is updated; the old ones are gone by then, so
-- they're passed in. Both values are logged, whichever of them changed.
INSERT INTO audit_logs (
    id,
    actor_type,
    actor_id,
    request_id,
    environment_id,
    environment_name,
    flag_id,
    flag_key,
    setting_old_enabled,
    setting_new_enabled,
    setting_old_fallthrough,
    setting_new_fallthrough,
    action,
    created_at
)
SELECT
    gen_random_uuid(),
    sqlc.arg('actor_type'),
    sqlc.arg('actor_id'),
    sqlc.arg('request_id'),
    e.id,
    e.name,
    f.id,
    f.key,
    sqlc.arg('old_enabled')::boolean,
    fs.enabled,
    sqlc.arg('old_fallthrough')::real,
    fs.fallthrough,
    'setting-updated',
    clock_timestamp()
FROM flag_settings AS fs
INNER JOIN environments AS e ON fs.environment_id = e.id
INNER JOIN flags AS f ON fs.flag_id = f.id
WHERE fs.id = sqlc.arg('setting_id');

-- name: AuditLogRuleCreated :exec
-- Logs a new rule once, in its setting's environment and about its flag, with
-- its name, serve, clauses and position, as made by the actor in the call. It
-- reads them all from the rule, so it runs after the rule is created.
INSERT INTO audit_logs (
    id,
    actor_type,
    actor_id,
    request_id,
    environment_id,
    environment_name,
    flag_id,
    flag_key,
    rule_id,
    rule_new_name,
    rule_new_serve,
    rule_new_clauses,
    rule_new_position,
    action,
    created_at
)
SELECT
    gen_random_uuid(),
    sqlc.arg('actor_type'),
    sqlc.arg('actor_id'),
    sqlc.arg('request_id'),
    e.id,
    e.name,
    f.id,
    f.key,
    r.id,
    r.name,
    r.serve,
    r.clauses,
    r.position,
    'rule-created',
    clock_timestamp()
FROM rules AS r
INNER JOIN flag_settings AS fs ON r.flag_setting_id = fs.id
INNER JOIN environments AS e ON fs.environment_id = e.id
INNER JOIN flags AS f ON fs.flag_id = f.id
WHERE r.id = sqlc.arg('rule_id');

-- name: AuditLogRuleUpdated :exec
-- Logs a rule's new name, serve and clauses once, in its setting's environment
-- and about its flag, next to the values they replaced, as made by the actor in
-- the call. It reads the new values, so it runs after the rule is updated; the
-- old ones are gone by then, so they're passed in. All three are logged,
-- whichever of them changed. The position isn't: updates never move a rule.
INSERT INTO audit_logs (
    id,
    actor_type,
    actor_id,
    request_id,
    environment_id,
    environment_name,
    flag_id,
    flag_key,
    rule_id,
    rule_old_name,
    rule_new_name,
    rule_old_serve,
    rule_new_serve,
    rule_old_clauses,
    rule_new_clauses,
    action,
    created_at
)
SELECT
    gen_random_uuid(),
    sqlc.arg('actor_type'),
    sqlc.arg('actor_id'),
    sqlc.arg('request_id'),
    e.id,
    e.name,
    f.id,
    f.key,
    r.id,
    sqlc.arg('old_name')::varchar,
    r.name,
    sqlc.arg('old_serve')::real,
    r.serve,
    sqlc.arg('old_clauses')::jsonb,
    r.clauses,
    'rule-updated',
    clock_timestamp()
FROM rules AS r
INNER JOIN flag_settings AS fs ON r.flag_setting_id = fs.id
INNER JOIN environments AS e ON fs.environment_id = e.id
INNER JOIN flags AS f ON fs.flag_id = f.id
WHERE r.id = sqlc.arg('rule_id');

-- name: AuditLogRulePositionChanged :exec
-- Logs a rule's move once, in its setting's environment and about its flag,
-- with its new position next to the one it left, as made by the actor in the
-- call. It reads the new position, so it runs after the rule is moved; the old
-- one is gone by then, so it's passed in. The rules shifted to keep positions
-- contiguous aren't logged: the move implies theirs.
INSERT INTO audit_logs (
    id,
    actor_type,
    actor_id,
    request_id,
    environment_id,
    environment_name,
    flag_id,
    flag_key,
    rule_id,
    rule_old_position,
    rule_new_position,
    action,
    created_at
)
SELECT
    gen_random_uuid(),
    sqlc.arg('actor_type'),
    sqlc.arg('actor_id'),
    sqlc.arg('request_id'),
    e.id,
    e.name,
    f.id,
    f.key,
    r.id,
    sqlc.arg('old_position')::integer,
    r.position,
    'rule-position-changed',
    clock_timestamp()
FROM rules AS r
INNER JOIN flag_settings AS fs ON r.flag_setting_id = fs.id
INNER JOIN environments AS e ON fs.environment_id = e.id
INNER JOIN flags AS f ON fs.flag_id = f.id
WHERE r.id = sqlc.arg('rule_id');

-- name: AuditLogRuleDeleted :exec
-- Logs a rule's deletion once, in its setting's environment and about its
-- flag, with the name, serve, clauses and position it had, as made by the
-- actor in the call. The rule is gone by then, so its id and values are passed
-- in; the environment and flag are read through its setting, which outlives
-- it. The rules shifted to fill its position aren't logged: the deletion
-- implies their move.
INSERT INTO audit_logs (
    id,
    actor_type,
    actor_id,
    request_id,
    environment_id,
    environment_name,
    flag_id,
    flag_key,
    rule_id,
    rule_old_name,
    rule_old_serve,
    rule_old_clauses,
    rule_old_position,
    action,
    created_at
)
SELECT
    gen_random_uuid(),
    sqlc.arg('actor_type'),
    sqlc.arg('actor_id'),
    sqlc.arg('request_id'),
    e.id,
    e.name,
    f.id,
    f.key,
    sqlc.arg('rule_id')::uuid,
    sqlc.arg('old_name')::varchar,
    sqlc.arg('old_serve')::real,
    sqlc.arg('old_clauses')::jsonb,
    sqlc.arg('old_position')::integer,
    'rule-deleted',
    clock_timestamp()
FROM flag_settings AS fs
INNER JOIN environments AS e ON fs.environment_id = e.id
INNER JOIN flags AS f ON fs.flag_id = f.id
WHERE fs.id = sqlc.arg('flag_setting_id');
