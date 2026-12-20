package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
	"uuid"

	"connectrpc.com/connect/v2"
	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"
	"github.com/lib/pq"
	"github.com/nazifbara/feature-flag-platform/api/internal/database"
	"github.com/nazifbara/feature-flag-platform/api/internal/testutil"
)

// auditLogCount counts the audit log entries straight from the table.
func auditLogCount(t *testing.T, store *Store) int {
	t.Helper()
	var n int
	if err := store.db.QueryRow("SELECT count(*) FROM audit_logs").Scan(&n); err != nil {
		t.Fatalf("counting audit logs: %v", err)
	}
	return n
}

// auditLogValues holds a valid value for each column an action may require or
// forbid.
var auditLogValues = map[string]any{
	"environment_id":          "9a3f6c2e-1b84-4d7a-8e5f-0c6d2b9a7e14",
	"environment_name":        "production",
	"environment_old_name":    "staging",
	"flag_id":                 "0b7e7f5e-8a51-4c3e-9d6a-2f1c5b8e4a90",
	"flag_key":                "new-checkout",
	"flag_old_key":            "checkout",
	"rule_id":                 "5d2c9a1e-3f47-4b8d-a6e0-7c19f2b4d385",
	"setting_old_enabled":     false,
	"setting_new_enabled":     true,
	"setting_old_fallthrough": 0,
	"setting_new_fallthrough": 0.5,
	"rule_old_name":           "beta",
	"rule_new_name":           "beta testers",
	"rule_old_serve":          0,
	"rule_new_serve":          1,
	"rule_old_clauses":        validClauses,
	"rule_new_clauses":        otherClauses,
	"rule_old_position":       0,
	"rule_new_position":       1,
}

// insertAuditLog inserts an entry by a user for action, with the columns given
// set to their auditLogValues and the others null.
func insertAuditLog(store *Store, actorType, action string, columns []string) error {
	names := []string{"actor_type", "action"}
	args := []any{actorType, action}
	for _, c := range columns {
		names = append(names, c)
		args = append(args, auditLogValues[c])
	}
	params := make([]string, len(args))
	for i := range args {
		params[i] = fmt.Sprintf("$%d", i+1)
	}
	_, err := store.db.Exec(fmt.Sprintf(`
		INSERT INTO audit_logs (id, actor_id, request_id, created_at, %s)
		VALUES (gen_random_uuid(), gen_random_uuid(), gen_random_uuid(), now(), %s)`,
		strings.Join(names, ", "), strings.Join(params, ", ")), args...)
	return err
}

// wantCheckViolation fails the test unless err is constraint rejecting the
// entry, and the table is left empty.
func wantCheckViolation(t *testing.T, store *Store, err error, constraint string) {
	t.Helper()
	const checkViolation = "23514"
	var pqErr *pq.Error
	if !errors.As(err, &pqErr) || string(pqErr.Code) != checkViolation || pqErr.Constraint != constraint {
		t.Fatalf("inserting the entry: error = %v, want %s to reject it", err, constraint)
	}
	if n := auditLogCount(t, store); n != 0 {
		t.Fatalf("%d audit logs after a rejected insert, want 0", n)
	}
}

// Readers rely on each action's entry having what it describes, and on the
// before and after sides being set only by the actions that have them, so each
// action takes its entry with exactly its columns and rejects it missing any of
// them or carrying any other.
func TestAuditLogsTableActionFields(t *testing.T) {
	store := newTestStore(t)
	env := []string{"environment_id", "environment_name"}
	flag := []string{"flag_id", "flag_key"}
	// Settings and rules belong to a flag in an environment; a flag's own
	// actions belong to no environment.
	setting := append(slices.Clone(env), flag...)
	rule := append(slices.Clone(setting), "rule_id")
	tests := []struct {
		action     string
		required   []string
		constraint string
	}{
		{"environment-created", env, "environment_named_fields"},
		{"environment-renamed", append(slices.Clone(env), "environment_old_name"), "environment_renamed_fields"},
		{"environment-deleted", env, "environment_named_fields"},
		{"flag-created", flag, "flag_named_fields"},
		{"flag-updated", append(slices.Clone(flag), "flag_old_key"), "flag_updated_fields"},
		{"flag-deleted", flag, "flag_named_fields"},
		{"flag-archived", flag, "flag_named_fields"},
		{"flag-unarchived", flag, "flag_named_fields"},
		{"setting-created", append(slices.Clone(setting), "setting_new_enabled", "setting_new_fallthrough"), "setting_created_fields"},
		{"setting-updated", append(slices.Clone(setting),
			"setting_old_enabled", "setting_new_enabled", "setting_old_fallthrough", "setting_new_fallthrough",
		), "setting_updated_fields"},
		{"rule-created", append(slices.Clone(rule),
			"rule_new_name", "rule_new_serve", "rule_new_clauses", "rule_new_position",
		), "rule_created_fields"},
		{"rule-updated", append(slices.Clone(rule),
			"rule_old_name", "rule_new_name", "rule_old_serve", "rule_new_serve", "rule_old_clauses", "rule_new_clauses",
		), "rule_updated_fields"},
		{"rule-deleted", append(slices.Clone(rule),
			"rule_old_name", "rule_old_serve", "rule_old_clauses", "rule_old_position",
		), "rule_deleted_fields"},
		{"rule-position-changed", append(slices.Clone(rule), "rule_old_position", "rule_new_position"), "rule_position_changed_fields"},
	}
	for _, test := range tests {
		t.Run(test.action+" with its columns", func(t *testing.T) {
			testutil.ResetDB(t, store.db)
			if err := insertAuditLog(store, "user", test.action, test.required); err != nil {
				t.Fatalf("inserting the entry: %v", err)
			}
		})
		for _, missing := range test.required {
			t.Run(test.action+" without "+missing, func(t *testing.T) {
				testutil.ResetDB(t, store.db)
				columns := slices.DeleteFunc(slices.Clone(test.required), func(c string) bool { return c == missing })
				wantCheckViolation(t, store, insertAuditLog(store, "user", test.action, columns), test.constraint)
			})
		}
		for extra := range auditLogValues {
			if slices.Contains(test.required, extra) {
				continue
			}
			t.Run(test.action+" with "+extra, func(t *testing.T) {
				testutil.ResetDB(t, store.db)
				columns := append(slices.Clone(test.required), extra)
				wantCheckViolation(t, store, insertAuditLog(store, "user", test.action, columns), test.constraint)
			})
		}
	}
}

// Only users make changes so far, so an entry naming another kind of actor or
// an action nothing logs is a bug, and the table rejects it.
func TestAuditLogsTableRejectsUnknownActorsAndActions(t *testing.T) {
	store := newTestStore(t)

	t.Run("unknown actor type", func(t *testing.T) {
		testutil.ResetDB(t, store.db)
		wantCheckViolation(t, store, insertAuditLog(store, "system", "flag-created", []string{"flag_id", "flag_key"}), "audit_logs_actor_type_check")
	})
	t.Run("unknown action", func(t *testing.T) {
		testutil.ResetDB(t, store.db)
		wantCheckViolation(t, store, insertAuditLog(store, "user", "flag-renamed", []string{"flag_id", "flag_key"}), "audit_logs_action_check")
	})
}

// auditEntry is what an audit log entry says, apart from its id.
type auditEntry struct {
	ActorType          string
	ActorID            uuid.UUID
	RequestID          uuid.UUID
	EnvironmentID      *uuid.UUID
	EnvironmentName    sql.NullString
	EnvironmentOldName sql.NullString
	FlagID             *uuid.UUID
	FlagKey            sql.NullString
	FlagOldKey         sql.NullString
	OldEnabled         sql.NullBool
	NewEnabled         sql.NullBool
	OldFallthrough     sql.NullFloat64
	NewFallthrough     sql.NullFloat64
	RuleID             *uuid.UUID
	RuleOldName        sql.NullString
	RuleNewName        sql.NullString
	RuleOldServe       sql.NullFloat64
	RuleNewServe       sql.NullFloat64
	RuleOldClauses     []byte
	RuleNewClauses     []byte
	RuleOldPosition    sql.NullInt32
	RuleNewPosition    sql.NullInt32
	Action             string
	CreatedAt          time.Time
}

// storedAuditEntries reads every audit log entry straight from the table,
// ordered by environment name, those without one first, then action, then
// flag key, those without one first.
func storedAuditEntries(t *testing.T, store *Store) []auditEntry {
	t.Helper()
	rows, err := store.db.Query(`
		SELECT actor_type, actor_id, request_id, environment_id, environment_name, environment_old_name, flag_id, flag_key,
		  flag_old_key, setting_old_enabled, setting_new_enabled, setting_old_fallthrough, setting_new_fallthrough,
		  rule_id, rule_old_name, rule_new_name, rule_old_serve, rule_new_serve, rule_old_clauses, rule_new_clauses,
		  rule_old_position, rule_new_position, action, created_at
		FROM audit_logs ORDER BY environment_name NULLS FIRST, action, flag_key NULLS FIRST`)
	if err != nil {
		t.Fatalf("reading audit logs: %v", err)
	}
	defer rows.Close()
	var entries []auditEntry
	for rows.Next() {
		var e auditEntry
		if err := rows.Scan(&e.ActorType, &e.ActorID, &e.RequestID, &e.EnvironmentID, &e.EnvironmentName, &e.EnvironmentOldName, &e.FlagID, &e.FlagKey,
			&e.FlagOldKey, &e.OldEnabled, &e.NewEnabled, &e.OldFallthrough, &e.NewFallthrough,
			&e.RuleID, &e.RuleOldName, &e.RuleNewName, &e.RuleOldServe, &e.RuleNewServe, &e.RuleOldClauses, &e.RuleNewClauses,
			&e.RuleOldPosition, &e.RuleNewPosition, &e.Action, &e.CreatedAt); err != nil {
			t.Fatalf("reading audit logs: %v", err)
		}
		entries = append(entries, e)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("reading audit logs: %v", err)
	}
	return entries
}

// flagCreation is a flag created in production and staging next to another
// flag, with its staging setting changed from the default, and the actor and
// request ID to log its creation under.
type flagCreation struct {
	production, staging database.Environment
	flag                database.Flag
	actorID, requestID  uuid.UUID
}

// setUpFlagCreation sets up a flagCreation with a new actor and request ID, and
// empties the audit log CreateFlag wrote to, so tests see only what the query
// they call logs.
func setUpFlagCreation(t *testing.T, store *Store) flagCreation {
	t.Helper()
	c := flagCreation{
		production: mustCreateEnv(t, store, "production"),
		staging:    mustCreateEnv(t, store, "staging"),
		actorID:    uuid.New(),
		requestID:  uuid.NewV7(),
	}
	mustCreateFlag(t, store, "old-checkout")
	c.flag = mustCreateFlag(t, store, "new-checkout")
	if _, err := store.db.Exec("UPDATE flag_settings SET enabled = true, fallthrough = 0.25 WHERE id = $1",
		mustSettingID(t, store, c.flag.ID, c.staging.ID)); err != nil {
		t.Fatalf("changing the staging setting: %v", err)
	}
	if _, err := store.db.Exec("TRUNCATE TABLE audit_logs"); err != nil {
		t.Fatalf("emptying the audit log: %v", err)
	}
	return c
}

// rejectNewAuditLogs makes writing to the audit log fail until the test ends.
func rejectNewAuditLogs(t *testing.T, store *Store) {
	t.Helper()
	if _, err := store.db.Exec("ALTER TABLE audit_logs ADD CONSTRAINT reject_new CHECK (false) NOT VALID"); err != nil {
		t.Fatalf("adding the constraint: %v", err)
	}
	t.Cleanup(func() {
		if _, err := store.db.Exec("ALTER TABLE audit_logs DROP CONSTRAINT reject_new"); err != nil {
			t.Errorf("dropping the constraint: %v", err)
		}
	})
}

// entry is the entry c's creation logs for action, in env or in none when env
// is nil, with the setting values given, stamped createdAt.
func (c flagCreation) entry(env *database.Environment, action string, enabled sql.NullBool, fall sql.NullFloat64, createdAt time.Time) auditEntry {
	e := auditEntry{
		ActorType: "user", ActorID: c.actorID, RequestID: c.requestID,
		FlagID: &c.flag.ID, FlagKey: sql.NullString{String: c.flag.Key, Valid: true},
		NewEnabled: enabled, NewFallthrough: fall,
		Action: action, CreatedAt: createdAt,
	}
	if env != nil {
		e.EnvironmentID = &env.ID
		e.EnvironmentName = sql.NullString{String: env.Name, Valid: true}
	}
	return e
}

// A flag's creation is logged once, in no environment, as made by the actor
// in the call, whatever environments there are. Its settings have entries
// of their own, and other flags have nothing logged.
func TestAuditLogFlagCreated(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()
	logCreation := func(c flagCreation) []auditEntry {
		t.Helper()
		err := store.Queries.AuditLogFlagCreated(ctx, database.AuditLogFlagCreatedParams{
			ActorType: "user", ActorID: c.actorID, RequestID: c.requestID, FlagID: c.flag.ID,
		})
		if err != nil {
			t.Fatalf("AuditLogFlagCreated(): %v", err)
		}
		got := storedAuditEntries(t, store)
		if len(got) != 1 {
			t.Fatalf("%d audit log entries, want 1: %+v", len(got), got)
		}
		return got
	}

	t.Run("with environments", func(t *testing.T) {
		testutil.ResetDB(t, store.db)
		c := setUpFlagCreation(t, store)
		got := logCreation(c)
		want := []auditEntry{c.entry(nil, "flag-created", sql.NullBool{}, sql.NullFloat64{}, got[0].CreatedAt)}
		if diff := cmp.Diff(want, got); diff != "" {
			t.Errorf("audit log entries mismatch (-want +got):\n%s", diff)
		}
	})

	// The flag is inserted directly: the store won't create one without an
	// environment, but its creation must be loggable regardless.
	t.Run("without environments", func(t *testing.T) {
		testutil.ResetDB(t, store.db)
		flag, err := store.Queries.CreateFlag(ctx, database.CreateFlagParams{Key: "new-checkout", Salt: "salt"})
		if err != nil {
			t.Fatalf("inserting the flag: %v", err)
		}
		c := flagCreation{flag: flag, actorID: uuid.New(), requestID: uuid.NewV7()}
		got := logCreation(c)
		want := []auditEntry{c.entry(nil, "flag-created", sql.NullBool{}, sql.NullFloat64{}, got[0].CreatedAt)}
		if diff := cmp.Diff(want, got); diff != "" {
			t.Errorf("audit log entries mismatch (-want +got):\n%s", diff)
		}
	})
}

// Each setting a new flag starts with is logged in its environment, as created
// by the actor in the call, with the values it has, not the defaults, and
// with nothing about other flags' settings.
func TestAuditLogSettingsCreatedForFlag(t *testing.T) {
	store := newTestStore(t)
	c := setUpFlagCreation(t, store)

	err := store.Queries.AuditLogSettingsCreatedForFlag(context.Background(), database.AuditLogSettingsCreatedForFlagParams{
		ActorType: "user", ActorID: c.actorID, RequestID: c.requestID, FlagID: c.flag.ID,
	})
	if err != nil {
		t.Fatalf("AuditLogSettingsCreatedForFlag(): %v", err)
	}

	got := storedAuditEntries(t, store)
	if len(got) == 0 {
		t.Fatalf("no audit log entries, want 2")
	}
	// One clock reading for the whole flag.
	createdAt := got[0].CreatedAt
	want := []auditEntry{
		c.entry(&c.production, "setting-created", sql.NullBool{Bool: false, Valid: true}, sql.NullFloat64{Float64: 0, Valid: true}, createdAt),
		c.entry(&c.staging, "setting-created", sql.NullBool{Bool: true, Valid: true}, sql.NullFloat64{Float64: 0.25, Valid: true}, createdAt),
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("audit log entries mismatch (-want +got):\n%s", diff)
	}
}

// A rename is logged once, in no environment, with the flag's new key next to
// the old one, as made by the actor in the call, whatever environments there
// are. Other flags have nothing logged.
func TestAuditLogFlagUpdated(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()
	// logRename renames c's flag to newKey, as UpdateFlag does before logging,
	// logs it and returns the entries, failing unless there's exactly one.
	logRename := func(c flagCreation, newKey string) []auditEntry {
		t.Helper()
		if _, err := store.db.Exec("UPDATE flags SET key = $1 WHERE id = $2", newKey, c.flag.ID); err != nil {
			t.Fatalf("renaming the flag: %v", err)
		}
		err := store.Queries.AuditLogFlagUpdated(ctx, database.AuditLogFlagUpdatedParams{
			ActorType: "user", ActorID: c.actorID, RequestID: c.requestID, OldKey: c.flag.Key, FlagID: c.flag.ID,
		})
		if err != nil {
			t.Fatalf("AuditLogFlagUpdated(): %v", err)
		}
		got := storedAuditEntries(t, store)
		if len(got) != 1 {
			t.Fatalf("%d audit log entries, want 1: %+v", len(got), got)
		}
		return got
	}
	// want is the entry for c's flag renamed to newKey.
	want := func(c flagCreation, newKey string, createdAt time.Time) []auditEntry {
		e := c.entry(nil, "flag-updated", sql.NullBool{}, sql.NullFloat64{}, createdAt)
		e.FlagKey = sql.NullString{String: newKey, Valid: true}
		e.FlagOldKey = sql.NullString{String: c.flag.Key, Valid: true}
		return []auditEntry{e}
	}

	t.Run("with environments", func(t *testing.T) {
		testutil.ResetDB(t, store.db)
		c := setUpFlagCreation(t, store)
		got := logRename(c, "checkout-v2")
		if diff := cmp.Diff(want(c, "checkout-v2", got[0].CreatedAt), got); diff != "" {
			t.Errorf("audit log entries mismatch (-want +got):\n%s", diff)
		}
	})

	t.Run("without environments", func(t *testing.T) {
		testutil.ResetDB(t, store.db)
		flag, err := store.Queries.CreateFlag(ctx, database.CreateFlagParams{Key: "new-checkout", Salt: "salt"})
		if err != nil {
			t.Fatalf("inserting the flag: %v", err)
		}
		c := flagCreation{flag: flag, actorID: uuid.New(), requestID: uuid.NewV7()}
		got := logRename(c, "checkout-v2")
		if diff := cmp.Diff(want(c, "checkout-v2", got[0].CreatedAt), got); diff != "" {
			t.Errorf("audit log entries mismatch (-want +got):\n%s", diff)
		}
	})
}

// A deletion is logged once, in no environment, with the flag's id and key as
// passed in, as made by the actor in the call, whatever environments there
// were. Its settings and other flags have nothing logged.
func TestAuditLogFlagDeleted(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()
	// logDeletion deletes c's flag, as DeleteFlag does before logging, logs it
	// and returns the entries, failing unless there's exactly one.
	logDeletion := func(c flagCreation) []auditEntry {
		t.Helper()
		if _, err := store.db.Exec("DELETE FROM flags WHERE id = $1", c.flag.ID); err != nil {
			t.Fatalf("deleting the flag: %v", err)
		}
		err := store.Queries.AuditLogFlagDeleted(ctx, database.AuditLogFlagDeletedParams{
			ActorType: "user", ActorID: c.actorID, RequestID: c.requestID, FlagID: c.flag.ID, FlagKey: c.flag.Key,
		})
		if err != nil {
			t.Fatalf("AuditLogFlagDeleted(): %v", err)
		}
		got := storedAuditEntries(t, store)
		if len(got) != 1 {
			t.Fatalf("%d audit log entries, want 1: %+v", len(got), got)
		}
		return got
	}

	t.Run("with environments", func(t *testing.T) {
		testutil.ResetDB(t, store.db)
		c := setUpFlagCreation(t, store)
		got := logDeletion(c)
		want := []auditEntry{c.entry(nil, "flag-deleted", sql.NullBool{}, sql.NullFloat64{}, got[0].CreatedAt)}
		if diff := cmp.Diff(want, got); diff != "" {
			t.Errorf("audit log entries mismatch (-want +got):\n%s", diff)
		}
	})

	t.Run("without environments", func(t *testing.T) {
		testutil.ResetDB(t, store.db)
		flag, err := store.Queries.CreateFlag(ctx, database.CreateFlagParams{Key: "new-checkout", Salt: "salt"})
		if err != nil {
			t.Fatalf("inserting the flag: %v", err)
		}
		c := flagCreation{flag: flag, actorID: uuid.New(), requestID: uuid.NewV7()}
		got := logDeletion(c)
		want := []auditEntry{c.entry(nil, "flag-deleted", sql.NullBool{}, sql.NullFloat64{}, got[0].CreatedAt)}
		if diff := cmp.Diff(want, got); diff != "" {
			t.Errorf("audit log entries mismatch (-want +got):\n%s", diff)
		}
	})
}

// An archiving is logged once, in no environment, with the flag's key, as made
// by the actor in the call, whatever environments there are. Its settings and
// other flags have nothing logged, and neither does a flag that isn't archived.
func TestAuditLogFlagArchived(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()
	// logArchiving archives c's flag, as ArchiveFlag does before logging, logs
	// it and returns the entries, failing unless there's exactly one.
	logArchiving := func(c flagCreation) []auditEntry {
		t.Helper()
		if _, err := store.db.Exec("UPDATE flags SET archived = true WHERE id = $1", c.flag.ID); err != nil {
			t.Fatalf("archiving the flag: %v", err)
		}
		err := store.Queries.AuditLogFlagArchived(ctx, database.AuditLogFlagArchivedParams{
			ActorType: "user", ActorID: c.actorID, RequestID: c.requestID, FlagID: c.flag.ID,
		})
		if err != nil {
			t.Fatalf("AuditLogFlagArchived(): %v", err)
		}
		got := storedAuditEntries(t, store)
		if len(got) != 1 {
			t.Fatalf("%d audit log entries, want 1: %+v", len(got), got)
		}
		return got
	}

	t.Run("with environments", func(t *testing.T) {
		testutil.ResetDB(t, store.db)
		c := setUpFlagCreation(t, store)
		got := logArchiving(c)
		want := []auditEntry{c.entry(nil, "flag-archived", sql.NullBool{}, sql.NullFloat64{}, got[0].CreatedAt)}
		if diff := cmp.Diff(want, got); diff != "" {
			t.Errorf("audit log entries mismatch (-want +got):\n%s", diff)
		}
	})

	t.Run("without environments", func(t *testing.T) {
		testutil.ResetDB(t, store.db)
		flag, err := store.Queries.CreateFlag(ctx, database.CreateFlagParams{Key: "new-checkout", Salt: "salt"})
		if err != nil {
			t.Fatalf("inserting the flag: %v", err)
		}
		c := flagCreation{flag: flag, actorID: uuid.New(), requestID: uuid.NewV7()}
		got := logArchiving(c)
		want := []auditEntry{c.entry(nil, "flag-archived", sql.NullBool{}, sql.NullFloat64{}, got[0].CreatedAt)}
		if diff := cmp.Diff(want, got); diff != "" {
			t.Errorf("audit log entries mismatch (-want +got):\n%s", diff)
		}
	})
	// Logging an archiving that didn't happen would put it on record as made.
	t.Run("flag not archived", func(t *testing.T) {
		testutil.ResetDB(t, store.db)
		c := setUpFlagCreation(t, store)
		err := store.Queries.AuditLogFlagArchived(ctx, database.AuditLogFlagArchivedParams{
			ActorType: "user", ActorID: c.actorID, RequestID: c.requestID, FlagID: c.flag.ID,
		})
		if err != nil {
			t.Fatalf("AuditLogFlagArchived(): %v", err)
		}
		if got := storedAuditEntries(t, store); len(got) != 0 {
			t.Errorf("%d audit log entries, want 0: %+v", len(got), got)
		}
	})
}

// An unarchiving is logged once, in no environment, with the flag's key, as
// made by the actor in the call, whatever environments there are. Its settings
// and other flags have nothing logged, and neither does a flag still archived.
func TestAuditLogFlagUnarchived(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()
	logUnarchiving := func(c flagCreation) []auditEntry {
		t.Helper()
		err := store.Queries.AuditLogFlagUnarchived(ctx, database.AuditLogFlagUnarchivedParams{
			ActorType: "user", ActorID: c.actorID, RequestID: c.requestID, FlagID: c.flag.ID,
		})
		if err != nil {
			t.Fatalf("AuditLogFlagUnarchived(): %v", err)
		}
		return storedAuditEntries(t, store)
	}

	// A new flag isn't archived, as after UnarchiveFlag.
	t.Run("with environments", func(t *testing.T) {
		testutil.ResetDB(t, store.db)
		c := setUpFlagCreation(t, store)
		got := logUnarchiving(c)
		if len(got) != 1 {
			t.Fatalf("%d audit log entries, want 1: %+v", len(got), got)
		}
		want := []auditEntry{c.entry(nil, "flag-unarchived", sql.NullBool{}, sql.NullFloat64{}, got[0].CreatedAt)}
		if diff := cmp.Diff(want, got); diff != "" {
			t.Errorf("audit log entries mismatch (-want +got):\n%s", diff)
		}
	})

	t.Run("without environments", func(t *testing.T) {
		testutil.ResetDB(t, store.db)
		flag, err := store.Queries.CreateFlag(ctx, database.CreateFlagParams{Key: "new-checkout", Salt: "salt"})
		if err != nil {
			t.Fatalf("inserting the flag: %v", err)
		}
		c := flagCreation{flag: flag, actorID: uuid.New(), requestID: uuid.NewV7()}
		got := logUnarchiving(c)
		if len(got) != 1 {
			t.Fatalf("%d audit log entries, want 1: %+v", len(got), got)
		}
		want := []auditEntry{c.entry(nil, "flag-unarchived", sql.NullBool{}, sql.NullFloat64{}, got[0].CreatedAt)}
		if diff := cmp.Diff(want, got); diff != "" {
			t.Errorf("audit log entries mismatch (-want +got):\n%s", diff)
		}
	})

	// Logging an unarchiving that didn't happen would put it on record as made.
	t.Run("flag still archived", func(t *testing.T) {
		testutil.ResetDB(t, store.db)
		c := setUpFlagCreation(t, store)
		if _, err := store.db.Exec("UPDATE flags SET archived = true WHERE id = $1", c.flag.ID); err != nil {
			t.Fatalf("archiving the flag: %v", err)
		}
		if got := logUnarchiving(c); len(got) != 0 {
			t.Errorf("%d audit log entries, want 0: %+v", len(got), got)
		}
	})
}

// envCreation is an environment created next to another, for two flags, with
// the setting of one of them changed from the default, and the actor and
// request ID to log its creation under.
type envCreation struct {
	env                   database.Environment
	darkMode, newCheckout database.Flag
	actorID, requestID    uuid.UUID
}

// setUpEnvCreation sets up an envCreation with a new actor and request, and
// empties the audit log the store wrote to, so tests see only what the query
// they call logs.
func setUpEnvCreation(t *testing.T, store *Store) envCreation {
	t.Helper()
	c := envCreation{
		darkMode:    mustCreateFlag(t, store, "dark-mode"),
		newCheckout: mustCreateFlag(t, store, "new-checkout"),
		actorID:     uuid.New(),
		requestID:   uuid.NewV7(),
	}
	mustCreateEnv(t, store, "staging")
	c.env = mustCreateEnv(t, store, "production")
	if _, err := store.db.Exec("UPDATE flag_settings SET enabled = true, fallthrough = 0.25 WHERE id = $1",
		mustSettingID(t, store, c.newCheckout.ID, c.env.ID)); err != nil {
		t.Fatalf("changing the new-checkout setting: %v", err)
	}
	if _, err := store.db.Exec("TRUNCATE TABLE audit_logs"); err != nil {
		t.Fatalf("emptying the audit log: %v", err)
	}
	return c
}

// envEntry is the entry c's creation logs for action, about flag or about
// none when flag is nil, with the setting values given, stamped createdAt.
func (c envCreation) envEntry(flag *database.Flag, action string, enabled sql.NullBool, fall sql.NullFloat64, createdAt time.Time) auditEntry {
	e := auditEntry{
		ActorType: "user", ActorID: c.actorID, RequestID: c.requestID,
		EnvironmentID: &c.env.ID, EnvironmentName: sql.NullString{String: c.env.Name, Valid: true},
		NewEnabled: enabled, NewFallthrough: fall,
		Action: action, CreatedAt: createdAt,
	}
	if flag != nil {
		e.FlagID = &flag.ID
		e.FlagKey = sql.NullString{String: flag.Key, Valid: true}
	}
	return e
}

// An environment's creation is logged once, naming it and no flag, as made by
// the actor in the call, whatever flags there are. Its settings have entries
// of their own, and other environments have nothing logged.
func TestAuditLogEnvCreated(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()
	logCreation := func(c envCreation) []auditEntry {
		t.Helper()
		err := store.Queries.AuditLogEnvCreated(ctx, database.AuditLogEnvCreatedParams{
			ActorType: "user", ActorID: c.actorID, RequestID: c.requestID, EnvironmentID: c.env.ID,
		})
		if err != nil {
			t.Fatalf("AuditLogEnvCreated(): %v", err)
		}
		got := storedAuditEntries(t, store)
		if len(got) != 1 {
			t.Fatalf("%d audit log entries, want 1: %+v", len(got), got)
		}
		return got
	}

	t.Run("with flags", func(t *testing.T) {
		testutil.ResetDB(t, store.db)
		c := setUpEnvCreation(t, store)
		got := logCreation(c)
		want := []auditEntry{c.envEntry(nil, "environment-created", sql.NullBool{}, sql.NullFloat64{}, got[0].CreatedAt)}
		if diff := cmp.Diff(want, got); diff != "" {
			t.Errorf("audit log entries mismatch (-want +got):\n%s", diff)
		}
	})

	t.Run("without flags", func(t *testing.T) {
		testutil.ResetDB(t, store.db)
		env, err := store.Queries.CreateEnv(ctx, "production")
		if err != nil {
			t.Fatalf("inserting the environment: %v", err)
		}
		c := envCreation{env: env, actorID: uuid.New(), requestID: uuid.NewV7()}
		got := logCreation(c)
		want := []auditEntry{c.envEntry(nil, "environment-created", sql.NullBool{}, sql.NullFloat64{}, got[0].CreatedAt)}
		if diff := cmp.Diff(want, got); diff != "" {
			t.Errorf("audit log entries mismatch (-want +got):\n%s", diff)
		}
	})
}

// Each setting a new environment starts with is logged for its flag, as
// created by the actor in the call, with the values it has, not the defaults,
// and with nothing about other environments' settings.
func TestAuditLogSettingsCreatedForEnv(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()

	t.Run("one entry per flag", func(t *testing.T) {
		testutil.ResetDB(t, store.db)
		c := setUpEnvCreation(t, store)
		err := store.Queries.AuditLogSettingsCreatedForEnv(ctx, database.AuditLogSettingsCreatedForEnvParams{
			ActorType: "user", ActorID: c.actorID, RequestID: c.requestID, EnvironmentID: c.env.ID,
		})
		if err != nil {
			t.Fatalf("AuditLogSettingsCreatedForEnv(): %v", err)
		}
		got := storedAuditEntries(t, store)
		if len(got) == 0 {
			t.Fatalf("no audit log entries, want 2")
		}
		// One clock reading for the whole environment.
		createdAt := got[0].CreatedAt
		want := []auditEntry{
			c.envEntry(&c.darkMode, "setting-created", sql.NullBool{Bool: false, Valid: true}, sql.NullFloat64{Float64: 0, Valid: true}, createdAt),
			c.envEntry(&c.newCheckout, "setting-created", sql.NullBool{Bool: true, Valid: true}, sql.NullFloat64{Float64: 0.25, Valid: true}, createdAt),
		}
		if diff := cmp.Diff(want, got); diff != "" {
			t.Errorf("audit log entries mismatch (-want +got):\n%s", diff)
		}
	})

	t.Run("no flags, no entries", func(t *testing.T) {
		testutil.ResetDB(t, store.db)
		env, err := store.Queries.CreateEnv(ctx, "production")
		if err != nil {
			t.Fatalf("inserting the environment: %v", err)
		}
		err = store.Queries.AuditLogSettingsCreatedForEnv(ctx, database.AuditLogSettingsCreatedForEnvParams{
			ActorType: "user", ActorID: uuid.New(), RequestID: uuid.NewV7(), EnvironmentID: env.ID,
		})
		if err != nil {
			t.Fatalf("AuditLogSettingsCreatedForEnv(): %v", err)
		}
		if n := auditLogCount(t, store); n != 0 {
			t.Errorf("%d audit log entries, want 0", n)
		}
	})
}

// A rename is logged once, naming the environment and no flag, with the new
// name read from it next to the old one passed in, as made by the actor in the
// call. Other environments have nothing logged.
func TestAuditLogEnvRenamed(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()
	c := setUpEnvCreation(t, store)
	if _, err := store.db.Exec("UPDATE environments SET name = 'qa' WHERE id = $1", c.env.ID); err != nil {
		t.Fatalf("renaming the environment: %v", err)
	}

	err := store.Queries.AuditLogEnvRenamed(ctx, database.AuditLogEnvRenamedParams{
		ActorType: "user", ActorID: c.actorID, RequestID: c.requestID, OldName: c.env.Name, EnvironmentID: c.env.ID,
	})
	if err != nil {
		t.Fatalf("AuditLogEnvRenamed(): %v", err)
	}

	got := storedAuditEntries(t, store)
	if len(got) != 1 {
		t.Fatalf("%d audit log entries, want 1: %+v", len(got), got)
	}
	want := c.envEntry(nil, "environment-renamed", sql.NullBool{}, sql.NullFloat64{}, got[0].CreatedAt)
	want.EnvironmentName = sql.NullString{String: "qa", Valid: true}
	want.EnvironmentOldName = sql.NullString{String: c.env.Name, Valid: true}
	if diff := cmp.Diff([]auditEntry{want}, got); diff != "" {
		t.Errorf("audit log entries mismatch (-want +got):\n%s", diff)
	}
}

// A deletion is logged once, naming no flag, with the environment's id and
// name as passed in, as made by the actor in the call, whatever flags there
// were. Its settings and other environments have nothing logged.
func TestAuditLogEnvDeleted(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()
	// logDeletion deletes c's environment, as DeleteEnv does before logging,
	// logs it and returns the entries, failing unless there's exactly one.
	logDeletion := func(c envCreation) []auditEntry {
		t.Helper()
		if _, err := store.db.Exec("DELETE FROM environments WHERE id = $1", c.env.ID); err != nil {
			t.Fatalf("deleting the environment: %v", err)
		}
		err := store.Queries.AuditLogEnvDeleted(ctx, database.AuditLogEnvDeletedParams{
			ActorType: "user", ActorID: c.actorID, RequestID: c.requestID,
			EnvironmentID: c.env.ID, EnvironmentName: c.env.Name,
		})
		if err != nil {
			t.Fatalf("AuditLogEnvDeleted(): %v", err)
		}
		got := storedAuditEntries(t, store)
		if len(got) != 1 {
			t.Fatalf("%d audit log entries, want 1: %+v", len(got), got)
		}
		return got
	}

	t.Run("with flags", func(t *testing.T) {
		testutil.ResetDB(t, store.db)
		c := setUpEnvCreation(t, store)
		got := logDeletion(c)
		want := []auditEntry{c.envEntry(nil, "environment-deleted", sql.NullBool{}, sql.NullFloat64{}, got[0].CreatedAt)}
		if diff := cmp.Diff(want, got); diff != "" {
			t.Errorf("audit log entries mismatch (-want +got):\n%s", diff)
		}
	})

	t.Run("without flags", func(t *testing.T) {
		testutil.ResetDB(t, store.db)
		env, err := store.Queries.CreateEnv(ctx, "production")
		if err != nil {
			t.Fatalf("inserting the environment: %v", err)
		}
		c := envCreation{env: env, actorID: uuid.New(), requestID: uuid.NewV7()}
		got := logDeletion(c)
		want := []auditEntry{c.envEntry(nil, "environment-deleted", sql.NullBool{}, sql.NullFloat64{}, got[0].CreatedAt)}
		if diff := cmp.Diff(want, got); diff != "" {
			t.Errorf("audit log entries mismatch (-want +got):\n%s", diff)
		}
	})
}

// An update is logged once, in its setting's environment and about its flag,
// with the new values read from the setting next to the old ones passed in,
// as made by the actor in the call. Both values are logged whichever changed,
// and other settings have nothing logged.
func TestAuditLogSettingUpdated(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()
	on := sql.NullBool{Bool: true, Valid: true}
	off := sql.NullBool{Bool: false, Valid: true}
	fall := func(f float64) sql.NullFloat64 { return sql.NullFloat64{Float64: f, Valid: true} }
	// logUpdate logs c's flag's setting in env as updated from oldEnabled and
	// oldFallthrough, and returns the entries.
	logUpdate := func(c flagCreation, env database.Environment, oldEnabled bool, oldFallthrough float32) []auditEntry {
		t.Helper()
		err := store.Queries.AuditLogSettingUpdated(ctx, database.AuditLogSettingUpdatedParams{
			ActorType: "user", ActorID: c.actorID, RequestID: c.requestID,
			OldEnabled: oldEnabled, OldFallthrough: oldFallthrough,
			SettingID: mustSettingID(t, store, c.flag.ID, env.ID),
		})
		if err != nil {
			t.Fatalf("AuditLogSettingUpdated(): %v", err)
		}
		return storedAuditEntries(t, store)
	}

	// setUpFlagCreation leaves staging's setting at true and 0.25, so it's
	// logged as moved there from the defaults.
	t.Run("both values changed", func(t *testing.T) {
		testutil.ResetDB(t, store.db)
		c := setUpFlagCreation(t, store)
		got := logUpdate(c, c.staging, false, 0)
		if len(got) != 1 {
			t.Fatalf("%d audit log entries, want 1: %+v", len(got), got)
		}
		want := c.entry(&c.staging, "setting-updated", on, fall(0.25), got[0].CreatedAt)
		want.OldEnabled, want.OldFallthrough = off, fall(0)
		if diff := cmp.Diff([]auditEntry{want}, got); diff != "" {
			t.Errorf("audit log entries mismatch (-want +got):\n%s", diff)
		}
	})

	// The schema needs both values on every entry, so an unchanged one is
	// logged with the same value on both sides.
	t.Run("one value changed", func(t *testing.T) {
		testutil.ResetDB(t, store.db)
		c := setUpFlagCreation(t, store)
		if _, err := store.db.Exec("UPDATE flag_settings SET fallthrough = 0.5 WHERE id = $1",
			mustSettingID(t, store, c.flag.ID, c.production.ID)); err != nil {
			t.Fatalf("changing the production setting: %v", err)
		}
		got := logUpdate(c, c.production, false, 0)
		if len(got) != 1 {
			t.Fatalf("%d audit log entries, want 1: %+v", len(got), got)
		}
		want := c.entry(&c.production, "setting-updated", off, fall(0.5), got[0].CreatedAt)
		want.OldEnabled, want.OldFallthrough = off, fall(0)
		if diff := cmp.Diff([]auditEntry{want}, got); diff != "" {
			t.Errorf("audit log entries mismatch (-want +got):\n%s", diff)
		}
	})
}

// ruleCreatedEntry is the entry logging rule's creation in env, about c's
// flag, as made by c's actor in c's call, stamped createdAt.
func (c flagCreation) ruleCreatedEntry(env *database.Environment, rule database.Rule, createdAt time.Time) auditEntry {
	e := c.entry(env, "rule-created", sql.NullBool{}, sql.NullFloat64{}, createdAt)
	e.RuleID = &rule.ID
	e.RuleNewName = sql.NullString{String: rule.Name, Valid: true}
	e.RuleNewServe = sql.NullFloat64{Float64: float64(rule.Serve), Valid: true}
	e.RuleNewClauses = rule.Clauses
	e.RuleNewPosition = sql.NullInt32{Int32: rule.Position, Valid: true}
	return e
}

// A rule's creation is logged once, in its setting's environment and about its
// flag, with every value the rule was created with, as made by the actor in
// the call. Other rules, in the same setting or another, have nothing logged.
func TestAuditLogRuleCreated(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()
	testutil.ResetDB(t, store.db)
	c := setUpFlagCreation(t, store)
	// The rules are inserted with the bare query, which logs nothing, so the
	// audit log only holds what AuditLogRuleCreated writes.
	insert := func(env database.Environment, position int32, name string, serve float32, clauses string) database.Rule {
		t.Helper()
		r, err := store.Queries.CreateRule(ctx, database.CreateRuleParams{
			FlagSettingID: mustSettingID(t, store, c.flag.ID, env.ID),
			Position:      position, Name: name, Serve: serve, Clauses: json.RawMessage(clauses),
		})
		if err != nil {
			t.Fatalf("inserting rule %q: %v", name, err)
		}
		return r
	}
	insert(c.staging, 0, "first", 1, validClauses)
	rule := insert(c.staging, 1, "benin", 0.25, otherClauses)
	insert(c.production, 0, "elsewhere", 0.5, validClauses)

	err := store.Queries.AuditLogRuleCreated(ctx, database.AuditLogRuleCreatedParams{
		ActorType: "user", ActorID: c.actorID, RequestID: c.requestID, RuleID: rule.ID,
	})
	if err != nil {
		t.Fatalf("AuditLogRuleCreated(): %v", err)
	}
	got := storedAuditEntries(t, store)
	if len(got) != 1 {
		t.Fatalf("%d audit log entries, want 1: %+v", len(got), got)
	}
	wantSameJSON(t, got[0].RuleNewClauses, otherClauses)
	want := c.ruleCreatedEntry(&c.staging, rule, got[0].CreatedAt)
	if diff := cmp.Diff([]auditEntry{want}, got); diff != "" {
		t.Errorf("audit log entries mismatch (-want +got):\n%s", diff)
	}
}

// An update is logged once, in its rule's environment and about its flag,
// with the new name, serve and clauses read from the rule next to the old
// ones passed in, as made by the actor in the call. The position isn't
// logged, and other rules have nothing logged.
func TestAuditLogRuleUpdated(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()
	testutil.ResetDB(t, store.db)
	c := setUpFlagCreation(t, store)
	// The rules are written with the bare queries, which log nothing, so the
	// audit log only holds what AuditLogRuleUpdated writes.
	insert := func(env database.Environment, position int32, name string) database.Rule {
		t.Helper()
		r, err := store.Queries.CreateRule(ctx, database.CreateRuleParams{
			FlagSettingID: mustSettingID(t, store, c.flag.ID, env.ID),
			Position:      position, Name: name, Serve: 0.25, Clauses: json.RawMessage(validClauses),
		})
		if err != nil {
			t.Fatalf("inserting rule %q: %v", name, err)
		}
		return r
	}
	insert(c.staging, 0, "first")
	old := insert(c.staging, 1, "benin")
	insert(c.production, 0, "elsewhere")
	rule, err := store.Queries.UpdateRule(ctx, database.UpdateRuleParams{
		ID: old.ID, Name: "togo", Serve: 0.5, Clauses: json.RawMessage(otherClauses),
	})
	if err != nil {
		t.Fatalf("updating the rule: %v", err)
	}

	err = store.Queries.AuditLogRuleUpdated(ctx, database.AuditLogRuleUpdatedParams{
		ActorType: "user", ActorID: c.actorID, RequestID: c.requestID,
		OldName: old.Name, OldServe: old.Serve, OldClauses: old.Clauses, RuleID: rule.ID,
	})
	if err != nil {
		t.Fatalf("AuditLogRuleUpdated(): %v", err)
	}
	got := storedAuditEntries(t, store)
	if len(got) != 1 {
		t.Fatalf("%d audit log entries, want 1: %+v", len(got), got)
	}
	wantSameJSON(t, got[0].RuleOldClauses, validClauses)
	wantSameJSON(t, got[0].RuleNewClauses, otherClauses)
	want := c.entry(&c.staging, "rule-updated", sql.NullBool{}, sql.NullFloat64{}, got[0].CreatedAt)
	want.RuleID = &rule.ID
	want.RuleOldName, want.RuleNewName = sql.NullString{String: "benin", Valid: true}, sql.NullString{String: "togo", Valid: true}
	want.RuleOldServe, want.RuleNewServe = sql.NullFloat64{Float64: 0.25, Valid: true}, sql.NullFloat64{Float64: 0.5, Valid: true}
	want.RuleOldClauses, want.RuleNewClauses = old.Clauses, rule.Clauses
	if diff := cmp.Diff([]auditEntry{want}, got); diff != "" {
		t.Errorf("audit log entries mismatch (-want +got):\n%s", diff)
	}
}

// A move is logged once, in its rule's environment and about its flag, with
// the new position read from the rule next to the old one passed in, as made
// by the actor in the call. Nothing else about the rule is logged, and other
// rules, the ones it shifted included, have nothing logged.
func TestAuditLogRulePositionChanged(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()
	testutil.ResetDB(t, store.db)
	c := setUpFlagCreation(t, store)
	// The rules are written with the bare queries, which log nothing, so the
	// audit log only holds what AuditLogRulePositionChanged writes.
	insert := func(env database.Environment, position int32, name string) database.Rule {
		t.Helper()
		r, err := store.Queries.CreateRule(ctx, database.CreateRuleParams{
			FlagSettingID: mustSettingID(t, store, c.flag.ID, env.ID),
			Position:      position, Name: name, Serve: 0.25, Clauses: json.RawMessage(validClauses),
		})
		if err != nil {
			t.Fatalf("inserting rule %q: %v", name, err)
		}
		return r
	}
	first := insert(c.staging, 0, "first")
	moved := insert(c.staging, 1, "benin")
	insert(c.production, 0, "elsewhere")
	// Swap the two staging rules, through a free position since positions are
	// unique in a setting.
	for _, step := range []struct {
		id       uuid.UUID
		position int32
	}{{first.ID, 2}, {moved.ID, 0}, {first.ID, 1}} {
		if _, err := store.Queries.ChangeRulePosition(ctx, database.ChangeRulePositionParams{ID: step.id, Position: step.position}); err != nil {
			t.Fatalf("moving rule %v to %d: %v", step.id, step.position, err)
		}
	}

	err := store.Queries.AuditLogRulePositionChanged(ctx, database.AuditLogRulePositionChangedParams{
		ActorType: "user", ActorID: c.actorID, RequestID: c.requestID, OldPosition: 1, RuleID: moved.ID,
	})
	if err != nil {
		t.Fatalf("AuditLogRulePositionChanged(): %v", err)
	}
	got := storedAuditEntries(t, store)
	if len(got) != 1 {
		t.Fatalf("%d audit log entries, want 1: %+v", len(got), got)
	}
	want := c.entry(&c.staging, "rule-position-changed", sql.NullBool{}, sql.NullFloat64{}, got[0].CreatedAt)
	want.RuleID = &moved.ID
	want.RuleOldPosition = sql.NullInt32{Int32: 1, Valid: true}
	want.RuleNewPosition = sql.NullInt32{Int32: 0, Valid: true}
	if diff := cmp.Diff([]auditEntry{want}, got); diff != "" {
		t.Errorf("audit log entries mismatch (-want +got):\n%s", diff)
	}
}

// A deletion is logged once, in its rule's environment and about its flag,
// with the rule's id and old values passed in, since the rule is gone, as made
// by the actor in the call. No new values are logged, and other rules have
// nothing logged.
func TestAuditLogRuleDeleted(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()
	testutil.ResetDB(t, store.db)
	c := setUpFlagCreation(t, store)
	// The rules are written with the bare queries, which log nothing, so the
	// audit log only holds what AuditLogRuleDeleted writes.
	insert := func(env database.Environment, position int32, name string) database.Rule {
		t.Helper()
		r, err := store.Queries.CreateRule(ctx, database.CreateRuleParams{
			FlagSettingID: mustSettingID(t, store, c.flag.ID, env.ID),
			Position:      position, Name: name, Serve: 0.25, Clauses: json.RawMessage(otherClauses),
		})
		if err != nil {
			t.Fatalf("inserting rule %q: %v", name, err)
		}
		return r
	}
	insert(c.staging, 0, "first")
	rule := insert(c.staging, 1, "benin")
	insert(c.production, 0, "elsewhere")
	if _, err := store.Queries.DeleteRule(ctx, rule.ID); err != nil {
		t.Fatalf("deleting the rule: %v", err)
	}

	err := store.Queries.AuditLogRuleDeleted(ctx, database.AuditLogRuleDeletedParams{
		ActorType: "user", ActorID: c.actorID, RequestID: c.requestID,
		RuleID: rule.ID, OldName: rule.Name, OldServe: rule.Serve, OldClauses: rule.Clauses, OldPosition: rule.Position,
		FlagSettingID: rule.FlagSettingID,
	})
	if err != nil {
		t.Fatalf("AuditLogRuleDeleted(): %v", err)
	}
	got := storedAuditEntries(t, store)
	if len(got) != 1 {
		t.Fatalf("%d audit log entries, want 1: %+v", len(got), got)
	}
	wantSameJSON(t, got[0].RuleOldClauses, otherClauses)
	want := c.entry(&c.staging, "rule-deleted", sql.NullBool{}, sql.NullFloat64{}, got[0].CreatedAt)
	want.RuleID = &rule.ID
	want.RuleOldName = sql.NullString{String: "benin", Valid: true}
	want.RuleOldServe = sql.NullFloat64{Float64: 0.25, Valid: true}
	want.RuleOldClauses = rule.Clauses
	want.RuleOldPosition = sql.NullInt32{Int32: 1, Valid: true}
	if diff := cmp.Diff([]auditEntry{want}, got); diff != "" {
		t.Errorf("audit log entries mismatch (-want +got):\n%s", diff)
	}
}

// listedEntry is an entry as the tests of ListAuditLogs set it up: what the
// filters and the order look at.
type listedEntry struct {
	id, actorID     uuid.UUID
	envID, flagID   *uuid.UUID
	envName         string
	envOldName      string
	flagKey, oldKey string
	action          string
	createdAt       time.Time
}

// insertListedEntry stores e with what its action requires, the setting
// values a setting-created entry needs included.
func insertListedEntry(t *testing.T, store *Store, e listedEntry) {
	t.Helper()
	null := func(s string) sql.NullString { return sql.NullString{String: s, Valid: s != ""} }
	var enabled sql.NullBool
	var fall sql.NullFloat64
	if e.action == "setting-created" {
		enabled, fall = sql.NullBool{Valid: true}, sql.NullFloat64{Valid: true}
	}
	_, err := store.db.Exec(`
		INSERT INTO audit_logs (id, actor_type, actor_id, request_id, environment_id, environment_name,
		  environment_old_name, flag_id, flag_key, flag_old_key, setting_new_enabled, setting_new_fallthrough,
		  action, created_at)
		VALUES ($1, 'user', $2, gen_random_uuid(), $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)`,
		e.id, e.actorID, e.envID, null(e.envName), null(e.envOldName), e.flagID, null(e.flagKey), null(e.oldKey),
		enabled, fall, e.action, e.createdAt)
	if err != nil {
		t.Fatalf("inserting the %s entry: %v", e.action, err)
	}
}

// listAllAuditLogs pages through ListAuditLogs with params, pageSize entries
// at a time, each page starting after the last entry of the one before, and
// gives the ids of every entry listed, in order.
func listAllAuditLogs(t *testing.T, store *Store, params database.ListAuditLogsParams, pageSize int32) []uuid.UUID {
	t.Helper()
	params.Limit = pageSize
	var ids []uuid.UUID
	for range 100 {
		page, err := store.Queries.ListAuditLogs(context.Background(), params)
		if err != nil {
			t.Fatalf("ListAuditLogs(): %v", err)
		}
		if len(page) > int(pageSize) {
			t.Fatalf("ListAuditLogs() gave %d entries, want at most the limit, %d", len(page), pageSize)
		}
		for _, e := range page {
			ids = append(ids, e.ID)
		}
		if len(page) < int(pageSize) {
			return ids
		}
		last := page[len(page)-1]
		params.AfterCreatedAt = sql.NullTime{Time: last.CreatedAt, Valid: true}
		params.AfterID = &last.ID
	}
	t.Fatal("ListAuditLogs() still giving full pages after 100 of them")
	return nil
}

// newestFirst gives the ids of entries in the order ListAuditLogs lists them:
// newest first, then by id, highest first, which is the order Postgres gives
// UUIDs, byte by byte.
func newestFirst(entries []listedEntry) []uuid.UUID {
	sorted := slices.Clone(entries)
	slices.SortFunc(sorted, func(a, b listedEntry) int {
		if c := b.createdAt.Compare(a.createdAt); c != 0 {
			return c
		}
		return strings.Compare(b.id.String(), a.id.String())
	})
	ids := make([]uuid.UUID, len(sorted))
	for i, e := range sorted {
		ids[i] = e.id
	}
	return ids
}

// Admins page through the audit log newest first, so every entry is listed
// exactly once however the pages fall, entries one write logs at one time
// included, and the limit caps each page.
func TestListAuditLogsPages(t *testing.T) {
	store := newTestStore(t)
	testutil.ResetDB(t, store.db)
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	var entries []listedEntry
	// Six entries share a time, as the settings created with one flag do,
	// with one before them and one after.
	for i, at := range []time.Time{base, base.Add(time.Hour), base.Add(time.Hour), base.Add(time.Hour),
		base.Add(time.Hour), base.Add(time.Hour), base.Add(time.Hour), base.Add(2 * time.Hour)} {
		flagID := uuid.New()
		e := listedEntry{id: uuid.New(), actorID: uuid.New(), flagID: &flagID,
			flagKey: fmt.Sprintf("flag-%d", i), action: "flag-created", createdAt: at}
		insertListedEntry(t, store, e)
		entries = append(entries, e)
	}
	want := newestFirst(entries)

	for _, pageSize := range []int32{1, 2, 3, 4, 8, 9} {
		t.Run(fmt.Sprintf("pages of %d", pageSize), func(t *testing.T) {
			if diff := cmp.Diff(want, listAllAuditLogs(t, store, database.ListAuditLogsParams{}, pageSize)); diff != "" {
				t.Errorf("listed ids mismatch (-want +got):\n%s", diff)
			}
		})
	}
}

// Each filter keeps only the entries it names, and filters given together keep
// only the entries every one of them keeps. Filtering by an environment keeps
// a flag's own actions, which name none, as they affect every environment.
// Filtering by a key pattern keeps entries made under a key it matches, as the
// flag's key or the key a rename replaced, whichever flag had it.
func TestListAuditLogsFilters(t *testing.T) {
	store := newTestStore(t)
	testutil.ResetDB(t, store.db)
	alice, bob := uuid.New(), uuid.New()
	production, staging := uuid.New(), uuid.New()
	// checkout is created, renamed to checkout-v2 and deleted, then a new
	// flag takes the key checkout.
	checkout, darkMode, newCheckout := uuid.New(), uuid.New(), uuid.New()
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	at := func(hours int) time.Time { return base.Add(time.Duration(hours) * time.Hour) }
	entry := func(action string, actor uuid.UUID, env *uuid.UUID, envName string, flag *uuid.UUID, key, oldKey string, hours int) listedEntry {
		return listedEntry{id: uuid.New(), actorID: actor, envID: env, envName: envName,
			flagID: flag, flagKey: key, oldKey: oldKey, action: action, createdAt: at(hours)}
	}
	prodCreated := entry("environment-created", alice, &production, "production", nil, "", "", 1)
	stagingCreated := entry("environment-created", bob, &staging, "staging", nil, "", "", 1)
	checkoutCreated := entry("flag-created", alice, nil, "", &checkout, "checkout", "", 2)
	checkoutInProd := entry("setting-created", alice, &production, "production", &checkout, "checkout", "", 2)
	checkoutInStaging := entry("setting-created", alice, &staging, "staging", &checkout, "checkout", "", 2)
	checkoutRenamed := entry("flag-updated", bob, nil, "", &checkout, "checkout-v2", "checkout", 3)
	darkModeCreated := entry("flag-created", bob, nil, "", &darkMode, "dark-mode", "", 4)
	darkModeInProd := entry("setting-created", bob, &production, "production", &darkMode, "dark-mode", "", 4)
	checkoutDeleted := entry("flag-deleted", alice, nil, "", &checkout, "checkout-v2", "", 5)
	newCheckoutCreated := entry("flag-created", alice, nil, "", &newCheckout, "checkout", "", 6)
	all := []listedEntry{prodCreated, stagingCreated, checkoutCreated, checkoutInProd, checkoutInStaging,
		checkoutRenamed, darkModeCreated, darkModeInProd, checkoutDeleted, newCheckoutCreated}
	for _, e := range all {
		insertListedEntry(t, store, e)
	}

	key := func(k string) sql.NullString { return sql.NullString{String: k, Valid: true} }
	tests := []struct {
		name   string
		params database.ListAuditLogsParams
		want   []listedEntry
	}{
		{"no filter", database.ListAuditLogsParams{}, all},
		{"actor", database.ListAuditLogsParams{ActorID: &alice},
			[]listedEntry{prodCreated, checkoutCreated, checkoutInProd, checkoutInStaging, checkoutDeleted, newCheckoutCreated}},
		{"environment keeps flags' own actions", database.ListAuditLogsParams{EnvironmentID: &production},
			[]listedEntry{prodCreated, checkoutCreated, checkoutInProd, checkoutRenamed, darkModeCreated, darkModeInProd, checkoutDeleted, newCheckoutCreated}},
		{"flag id across renames and deletion", database.ListAuditLogsParams{FlagID: &checkout},
			[]listedEntry{checkoutCreated, checkoutInProd, checkoutInStaging, checkoutRenamed, checkoutDeleted}},
		{"key, as key or replaced key, of any flag", database.ListAuditLogsParams{FlagKey: key("checkout")},
			[]listedEntry{checkoutCreated, checkoutInProd, checkoutInStaging, checkoutRenamed, newCheckoutCreated}},
		{"key a rename gave", database.ListAuditLogsParams{FlagKey: key("checkout-v2")},
			[]listedEntry{checkoutRenamed, checkoutDeleted}},
		// Keys hold only letters, digits and -, so a % or _ in the key filter
		// can only be a wildcard.
		{"key pattern", database.ListAuditLogsParams{FlagKey: key("checkout%")},
			[]listedEntry{checkoutCreated, checkoutInProd, checkoutInStaging, checkoutRenamed, checkoutDeleted, newCheckoutCreated}},
		{"key pattern for a single character", database.ListAuditLogsParams{FlagKey: key("dark_mode")},
			[]listedEntry{darkModeCreated, darkModeInProd}},
		{"key and flag id", database.ListAuditLogsParams{FlagKey: key("checkout"), FlagID: &newCheckout},
			[]listedEntry{newCheckoutCreated}},
		{"environment and flag", database.ListAuditLogsParams{EnvironmentID: &production, FlagID: &checkout},
			[]listedEntry{checkoutCreated, checkoutInProd, checkoutRenamed, checkoutDeleted}},
		{"from inclusive, to exclusive", database.ListAuditLogsParams{
			From: sql.NullTime{Time: at(2), Valid: true}, To: sql.NullTime{Time: at(4), Valid: true}},
			[]listedEntry{checkoutCreated, checkoutInProd, checkoutInStaging, checkoutRenamed}},
		{"from only", database.ListAuditLogsParams{From: sql.NullTime{Time: at(5), Valid: true}},
			[]listedEntry{checkoutDeleted, newCheckoutCreated}},
		{"to only", database.ListAuditLogsParams{To: sql.NullTime{Time: at(2), Valid: true}},
			[]listedEntry{prodCreated, stagingCreated}},
		{"nothing matches", database.ListAuditLogsParams{ActorID: &bob, FlagID: &newCheckout}, nil},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			// Pages of 2 make every filter work across pages too.
			got := listAllAuditLogs(t, store, test.params, 2)
			if diff := cmp.Diff(newestFirst(test.want), got, cmpopts.EquateEmpty()); diff != "" {
				t.Errorf("listed ids mismatch (-want +got):\n%s", diff)
			}
		})
	}
}

// Filtering by an environment name pattern keeps entries made under a name it
// matches, as the environment's name or the name a rename replaced, whichever
// environment had it, so a deleted environment's history can be found by
// name. Like filtering by an environment's id, it keeps a flag's own actions,
// as they affect every environment.
func TestListAuditLogsEnvironmentNameFilter(t *testing.T) {
	store := newTestStore(t)
	testutil.ResetDB(t, store.db)
	actor := uuid.New()
	// prod is created, renamed to production and deleted, then a new
	// environment takes the name prod.
	prod, newProd, staging, checkout := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	at := func(hours int) time.Time { return base.Add(time.Duration(hours) * time.Hour) }
	env := func(action string, id *uuid.UUID, name, oldName string, hours int) listedEntry {
		return listedEntry{id: uuid.New(), actorID: actor, envID: id, envName: name, envOldName: oldName,
			action: action, createdAt: at(hours)}
	}
	setting := func(id *uuid.UUID, name string, hours int) listedEntry {
		return listedEntry{id: uuid.New(), actorID: actor, envID: id, envName: name, flagID: &checkout,
			flagKey: "checkout", action: "setting-created", createdAt: at(hours)}
	}
	prodCreated := env("environment-created", &prod, "prod", "", 1)
	stagingCreated := env("environment-created", &staging, "staging", "", 1)
	checkoutInProd := setting(&prod, "prod", 2)
	checkoutInStaging := setting(&staging, "staging", 2)
	prodRenamed := env("environment-renamed", &prod, "production", "prod", 3)
	checkoutArchived := listedEntry{id: uuid.New(), actorID: actor, flagID: &checkout, flagKey: "checkout",
		action: "flag-archived", createdAt: at(4)}
	prodDeleted := env("environment-deleted", &prod, "production", "", 5)
	newProdCreated := env("environment-created", &newProd, "prod", "", 6)
	for _, e := range []listedEntry{prodCreated, stagingCreated, checkoutInProd, checkoutInStaging,
		prodRenamed, checkoutArchived, prodDeleted, newProdCreated} {
		insertListedEntry(t, store, e)
	}

	name := func(n string) sql.NullString { return sql.NullString{String: n, Valid: true} }
	tests := []struct {
		name   string
		params database.ListAuditLogsParams
		want   []listedEntry
	}{
		{"name, as name or replaced name, of any environment", database.ListAuditLogsParams{EnvironmentName: name("prod")},
			[]listedEntry{prodCreated, checkoutInProd, prodRenamed, checkoutArchived, newProdCreated}},
		{"name a rename gave", database.ListAuditLogsParams{EnvironmentName: name("production")},
			[]listedEntry{prodRenamed, checkoutArchived, prodDeleted}},
		{"name pattern", database.ListAuditLogsParams{EnvironmentName: name("prod%")},
			[]listedEntry{prodCreated, checkoutInProd, prodRenamed, checkoutArchived, prodDeleted, newProdCreated}},
		{"name and environment id", database.ListAuditLogsParams{EnvironmentName: name("prod"), EnvironmentID: &newProd},
			[]listedEntry{checkoutArchived, newProdCreated}},
		{"name and flag", database.ListAuditLogsParams{EnvironmentName: name("staging"), FlagID: &checkout},
			[]listedEntry{checkoutInStaging, checkoutArchived}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got := listAllAuditLogs(t, store, test.params, 2)
			if diff := cmp.Diff(newestFirst(test.want), got, cmpopts.EquateEmpty()); diff != "" {
				t.Errorf("listed ids mismatch (-want +got):\n%s", diff)
			}
		})
	}
}

// insertPagedEntries stores n flag-created entries for the store's paging
// tests, an hour apart, except that the ten around the end of the first page
// share a time, as the entries one write logs do. It gives their ids newest
// first, the order ListAuditLogs lists them in.
func insertPagedEntries(t *testing.T, store *Store, n int) []uuid.UUID {
	t.Helper()
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	var entries []listedEntry
	for i := range n {
		// Listed newest first, the entry at i from the end is at position i.
		pos := n - 1 - i
		at := base.Add(time.Duration(i) * time.Hour)
		if pos >= MaxAuditLogsPerPage-5 && pos < MaxAuditLogsPerPage+5 {
			at = base.Add(time.Duration(n-MaxAuditLogsPerPage) * time.Hour)
		}
		flagID := uuid.New()
		e := listedEntry{id: uuid.New(), actorID: uuid.New(), flagID: &flagID,
			flagKey: fmt.Sprintf("flag-%d", i), action: "flag-created", createdAt: at}
		insertListedEntry(t, store, e)
		entries = append(entries, e)
	}
	return newestFirst(entries)
}

// idsOf gives the ids of logs, in order.
func idsOf(logs []database.AuditLog) []uuid.UUID {
	ids := make([]uuid.UUID, len(logs))
	for i, l := range logs {
		ids[i] = l.ID
	}
	return ids
}

// Admins read the audit log a page at a time, newest first: each page holds at
// most MaxAuditLogsPerPage entries, its cursor leads to the next, and the last
// page has none, so following the cursors lists every entry once, entries one
// write logs at one time included.
func TestListAuditLogsStorePages(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()

	t.Run("empty log gives no entries and no cursor", func(t *testing.T) {
		testutil.ResetDB(t, store.db)
		got, next, err := store.ListAuditLogs(ctx, nil, ListAuditLogsFilter{})
		if err != nil {
			t.Fatalf("ListAuditLogs(): %v", err)
		}
		if len(got) != 0 {
			t.Fatalf("ListAuditLogs() returned %d entries, want 0", len(got))
		}
		if next != nil {
			t.Fatalf("ListAuditLogs() next cursor = %+v, want nil", *next)
		}
	})

	t.Run("zero or incomplete cursor starts at the newest", func(t *testing.T) {
		testutil.ResetDB(t, store.db)
		want := insertPagedEntries(t, store, 3)
		cursors := map[string]*AuditLogsCursor{
			"zero":          {},
			"only time set": {AfterCreatedAt: time.Date(2026, 1, 1, 1, 0, 0, 0, time.UTC)},
			"only id set":   {AfterID: want[0]},
		}
		for name, cursor := range cursors {
			t.Run(name, func(t *testing.T) {
				got, next, err := store.ListAuditLogs(ctx, cursor, ListAuditLogsFilter{})
				if err != nil {
					t.Fatalf("ListAuditLogs(): %v", err)
				}
				if diff := cmp.Diff(want, idsOf(got)); diff != "" {
					t.Fatalf("ListAuditLogs() ids mismatch (-want +got):\n%s", diff)
				}
				if next != nil {
					t.Fatalf("ListAuditLogs() next cursor = %+v, want nil", *next)
				}
			})
		}
	})

	t.Run("a full page is the last when nothing follows it", func(t *testing.T) {
		testutil.ResetDB(t, store.db)
		want := insertPagedEntries(t, store, MaxAuditLogsPerPage)
		got, next, err := store.ListAuditLogs(ctx, nil, ListAuditLogsFilter{})
		if err != nil {
			t.Fatalf("ListAuditLogs(): %v", err)
		}
		if diff := cmp.Diff(want, idsOf(got)); diff != "" {
			t.Fatalf("ListAuditLogs() ids mismatch (-want +got):\n%s", diff)
		}
		if next != nil {
			t.Fatalf("ListAuditLogs() next cursor = %+v, want nil", *next)
		}
	})

	t.Run("one entry past a page gives a second page", func(t *testing.T) {
		testutil.ResetDB(t, store.db)
		want := insertPagedEntries(t, store, MaxAuditLogsPerPage+1)
		first, next, err := store.ListAuditLogs(ctx, nil, ListAuditLogsFilter{})
		if err != nil {
			t.Fatalf("ListAuditLogs(): %v", err)
		}
		if diff := cmp.Diff(want[:MaxAuditLogsPerPage], idsOf(first)); diff != "" {
			t.Fatalf("first page ids mismatch (-want +got):\n%s", diff)
		}
		if next == nil {
			t.Fatal("first page next cursor = nil, want one")
		}
		second, next, err := store.ListAuditLogs(ctx, next, ListAuditLogsFilter{})
		if err != nil {
			t.Fatalf("ListAuditLogs(): %v", err)
		}
		if diff := cmp.Diff(want[MaxAuditLogsPerPage:], idsOf(second)); diff != "" {
			t.Fatalf("second page ids mismatch (-want +got):\n%s", diff)
		}
		if next != nil {
			t.Fatalf("second page next cursor = %+v, want nil", *next)
		}
	})

	// The entries sharing a time straddle the end of the first page, so a
	// cursor that doesn't tell them apart skips or repeats some.
	t.Run("following cursors lists every entry once", func(t *testing.T) {
		testutil.ResetDB(t, store.db)
		want := insertPagedEntries(t, store, 2*MaxAuditLogsPerPage+7)
		var got []uuid.UUID
		var cursor *AuditLogsCursor
		for pages := 1; ; pages++ {
			if pages > 4 {
				t.Fatalf("still paging after %d pages, want 3", pages-1)
			}
			page, next, err := store.ListAuditLogs(ctx, cursor, ListAuditLogsFilter{})
			if err != nil {
				t.Fatalf("ListAuditLogs() page %d: %v", pages, err)
			}
			if len(page) > MaxAuditLogsPerPage {
				t.Fatalf("page %d has %d entries, want at most %d", pages, len(page), MaxAuditLogsPerPage)
			}
			got = append(got, idsOf(page)...)
			if next == nil {
				break
			}
			cursor = next
		}
		if diff := cmp.Diff(want, got); diff != "" {
			t.Errorf("listed ids mismatch (-want +got):\n%s", diff)
		}
	})

	// The filters reach the query, page after page.
	t.Run("filters apply to every page", func(t *testing.T) {
		testutil.ResetDB(t, store.db)
		insertPagedEntries(t, store, 2*MaxAuditLogsPerPage)
		actor := uuid.New()
		var want []listedEntry
		for i := range MaxAuditLogsPerPage + 3 {
			flagID := uuid.New()
			e := listedEntry{id: uuid.New(), actorID: actor, flagID: &flagID, flagKey: fmt.Sprintf("mine-%d", i),
				action: "flag-created", createdAt: time.Date(2026, 2, 1, i, 0, 0, 0, time.UTC)}
			insertListedEntry(t, store, e)
			want = append(want, e)
		}
		filter := ListAuditLogsFilter{ActorID: &actor}
		first, next, err := store.ListAuditLogs(ctx, nil, filter)
		if err != nil {
			t.Fatalf("ListAuditLogs(): %v", err)
		}
		if next == nil {
			t.Fatal("first page next cursor = nil, want one")
		}
		second, next, err := store.ListAuditLogs(ctx, next, filter)
		if err != nil {
			t.Fatalf("ListAuditLogs(): %v", err)
		}
		if diff := cmp.Diff(newestFirst(want), append(idsOf(first), idsOf(second)...)); diff != "" {
			t.Errorf("listed ids mismatch (-want +got):\n%s", diff)
		}
		if next != nil {
			t.Errorf("second page next cursor = %+v, want nil", *next)
		}
	})
}

// A failed listing reports why as the store's message, with no entries and no
// cursor.
func TestListAuditLogsReportsErrors(t *testing.T) {
	store := newTestStore(t)
	testutil.ResetDB(t, store.db)
	insertPagedEntries(t, store, 1)

	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	expired, cancelExpired := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancelExpired()

	tests := map[string]struct {
		ctx  context.Context
		want *connect.Error
	}{
		"canceled context": {canceled, connect.NewError(connect.CodeCanceled, "can't list the logs")},
		"expired deadline": {expired, connect.NewError(connect.CodeDeadlineExceeded, "can't list the logs")},
	}
	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			got, next, err := store.ListAuditLogs(test.ctx, nil, ListAuditLogsFilter{})
			wantConnectErr(t, err, test.want)
			if got != nil || next != nil {
				t.Errorf("ListAuditLogs() = %v, %v on error, want nil, nil", got, next)
			}
		})
	}
}

// Every field of ListAuditLogsFilter narrows the listing instead of being
// silently dropped on its way to the query.
func TestListAuditLogsStoreFilters(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()
	testutil.ResetDB(t, store.db)

	actorA, actorB := uuid.New(), uuid.New()
	envA, envB := uuid.New(), uuid.New()
	flagA, flagB := uuid.New(), uuid.New()
	t1 := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	t2 := time.Date(2026, 1, 1, 11, 0, 0, 0, time.UTC)
	t3 := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)

	e1 := listedEntry{
		id: uuid.New(), actorID: actorA,
		envID: &envA, envName: "prod",
		flagID: &flagA, flagKey: "checkout",
		action: "setting-created", createdAt: t1,
	}
	e2 := listedEntry{
		id: uuid.New(), actorID: actorB,
		envID: &envB, envName: "staging",
		flagID: &flagB, flagKey: "search",
		action: "setting-created", createdAt: t2,
	}
	e3 := listedEntry{
		id: uuid.New(), actorID: actorB,
		envID: &envB, envName: "staging",
		flagID: &flagB, flagKey: "search",
		action: "setting-created", createdAt: t3,
	}
	for _, e := range []listedEntry{e1, e2, e3} {
		insertListedEntry(t, store, e)
	}

	envName := "prod"
	flagKey := "checkout"

	tests := map[string]struct {
		filter ListAuditLogsFilter
		want   []uuid.UUID
	}{
		"actor": {
			filter: ListAuditLogsFilter{ActorID: &actorA},
			want:   []uuid.UUID{e1.id},
		},
		"environment id": {
			filter: ListAuditLogsFilter{EnvironmentID: &envA},
			want:   []uuid.UUID{e1.id},
		},
		"environment name": {
			filter: ListAuditLogsFilter{EnvironmentName: &envName},
			want:   []uuid.UUID{e1.id},
		},
		"flag id": {
			filter: ListAuditLogsFilter{FlagID: &flagA},
			want:   []uuid.UUID{e1.id},
		},
		"flag key": {
			filter: ListAuditLogsFilter{FlagKey: &flagKey},
			want:   []uuid.UUID{e1.id},
		},
		"from": {
			filter: ListAuditLogsFilter{From: &t2},
			want:   []uuid.UUID{e3.id, e2.id},
		},
		"to": {
			filter: ListAuditLogsFilter{To: &t2},
			want:   []uuid.UUID{e1.id},
		},
		"from and to": {
			filter: ListAuditLogsFilter{
				From: &t2,
				To:   &t3,
			},
			want: []uuid.UUID{e2.id},
		},
	}

	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			got, next, err := store.ListAuditLogs(ctx, nil, test.filter)
			if err != nil {
				t.Fatalf("ListAuditLogs(): %v", err)
			}
			if diff := cmp.Diff(test.want, idsOf(got)); diff != "" {
				t.Errorf("ListAuditLogs() ids mismatch (-want +got):\n%s", diff)
			}
			if next != nil {
				t.Errorf("ListAuditLogs() next cursor = %+v, want nil", *next)
			}
		})
	}
}

// Environment name and flag key filters match substrings case-insensitively
// and treat LIKE metacharacters (%, _, \) as literal characters.
func TestListAuditLogsStorePatternFilters(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()
	testutil.ResetDB(t, store.db)

	actor := uuid.New()
	base := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	entry := func(i int, envName, flagKey string) listedEntry {
		envID, flagID := uuid.New(), uuid.New()
		e := listedEntry{
			id: uuid.New(), actorID: actor,
			envID: &envID, envName: envName,
			flagID: &flagID, flagKey: flagKey,
			action: "setting-created", createdAt: base.Add(time.Duration(i) * time.Hour),
		}
		insertListedEntry(t, store, e)
		return e
	}

	eProd := entry(1, "us-prod-1", "checkout-v2")
	eUnderscore := entry(2, "us_east", "flag-a")
	eNoUnderscore := entry(3, "useast", "flag-b")
	eOtherChar := entry(4, "usxeast", "flag-c")
	ePercent := entry(5, "50%off", "flag-d")
	eNoPercent := entry(6, "50xoff", "flag-e")
	eBackslash := entry(7, `a\b`, "flag-f")
	eNoBackslash := entry(8, "ab", "flag-g")
	// An environment-only entry has no flag_key, so a blank flag key filter
	// that sends "%%" instead of NULL drops it.
	envOnlyID := uuid.New()
	eEnvOnly := listedEntry{
		id: uuid.New(), actorID: actor,
		envID: &envOnlyID, envName: "dev",
		action: "environment-created", createdAt: base.Add(9 * time.Hour),
	}
	insertListedEntry(t, store, eEnvOnly)

	allEntries := []listedEntry{
		eProd, eUnderscore, eNoUnderscore, eOtherChar,
		ePercent, eNoPercent, eBackslash, eNoBackslash, eEnvOnly,
	}

	strPtr := func(s string) *string { return &s }

	tests := map[string]struct {
		filter ListAuditLogsFilter
		want   []uuid.UUID
	}{
		"env name substring and case-insensitive": {
			filter: ListAuditLogsFilter{EnvironmentName: strPtr("  PROD ")},
			want:   []uuid.UUID{eProd.id},
		},
		"flag key substring and case-insensitive": {
			filter: ListAuditLogsFilter{FlagKey: strPtr("  ChEcKoUt ")},
			want:   []uuid.UUID{eProd.id},
		},
		"literal underscore in env name": {
			filter: ListAuditLogsFilter{EnvironmentName: strPtr("us_east")},
			want:   []uuid.UUID{eUnderscore.id},
		},
		"literal percent in env name": {
			filter: ListAuditLogsFilter{EnvironmentName: strPtr("50%")},
			want:   []uuid.UUID{ePercent.id},
		},
		"literal backslash in env name": {
			filter: ListAuditLogsFilter{EnvironmentName: strPtr(`a\b`)},
			want:   []uuid.UUID{eBackslash.id},
		},
		"non-key characters in flag key return no matches": {
			filter: ListAuditLogsFilter{FlagKey: strPtr("flag_a")},
			want:   []uuid.UUID{},
		},
		"blank env name acts as no filter": {
			filter: ListAuditLogsFilter{EnvironmentName: strPtr("   ")},
			want:   newestFirst(allEntries),
		},
		"blank flag key acts as no filter": {
			filter: ListAuditLogsFilter{FlagKey: strPtr("   ")},
			want:   newestFirst(allEntries),
		},
	}

	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			got, next, err := store.ListAuditLogs(ctx, nil, test.filter)
			if err != nil {
				t.Fatalf("ListAuditLogs(): %v", err)
			}
			if diff := cmp.Diff(test.want, idsOf(got)); diff != "" {
				t.Errorf("ListAuditLogs() ids mismatch (-want +got):\n%s", diff)
			}
			if next != nil {
				t.Errorf("ListAuditLogs() next cursor = %+v, want nil", *next)
			}
		})
	}
}

// The audit log is append-only: UPDATE and DELETE are rejected by the database
// trigger—even when no rows match—while the stored entry stays intact.
func TestAuditLogsAppendOnly(t *testing.T) {
	store := newTestStore(t)
	testutil.ResetDB(t, store.db)

	flagID := uuid.New()
	entry := listedEntry{
		id: uuid.New(), actorID: uuid.New(),
		flagID: &flagID, flagKey: "checkout",
		action: "flag-created", createdAt: time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC),
	}
	insertListedEntry(t, store, entry)

	tests := map[string]string{
		"update existing row":    `UPDATE audit_logs SET flag_key = 'tampered' WHERE id = $1`,
		"delete existing row":    `DELETE FROM audit_logs WHERE id = $1`,
		"update matching 0 rows": `UPDATE audit_logs SET flag_key = 'tampered' WHERE id <> $1 AND false`,
		"delete matching 0 rows": `DELETE FROM audit_logs WHERE id <> $1 AND false`,
	}

	for name, query := range tests {
		t.Run(name, func(t *testing.T) {
			_, err := store.db.Exec(query, entry.id)
			var pqErr *pq.Error
			if !errors.As(err, &pqErr) {
				t.Fatalf("Exec() error = %v, want *pq.Error", err)
			}
			if pqErr.Code != "23001" {
				t.Errorf("Exec() SQLSTATE = %q (%s), want 23001 (restrict_violation)", pqErr.Code, pqErr.Message)
			}
		})
	}

	got, _, err := store.ListAuditLogs(context.Background(), nil, ListAuditLogsFilter{})
	if err != nil {
		t.Fatalf("ListAuditLogs(): %v", err)
	}
	if len(got) != 1 || got[0].ID != entry.id || got[0].FlagKey.String != "checkout" {
		t.Fatalf("audit_logs after blocked mutations = %+v, want intact entry %s", got, entry.id)
	}
}
