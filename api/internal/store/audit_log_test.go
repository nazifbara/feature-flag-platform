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

	"github.com/google/go-cmp/cmp"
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
	if _, err := store.db.Exec("DELETE FROM audit_logs"); err != nil {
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
	if _, err := store.db.Exec("DELETE FROM audit_logs"); err != nil {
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
