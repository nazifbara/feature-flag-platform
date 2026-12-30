package sdk

import (
	"errors"
	"sync"
	"testing"
	"uuid"

	"github.com/nazifbara/feature-flag-platform/evaluator"
	flagsettingv1 "github.com/nazifbara/feature-flag-platform/gen/go/ffp/flagsetting/v1"
	sdkv1 "github.com/nazifbara/feature-flag-platform/gen/go/ffp/sdk/v1"
)

func frClause() []*flagsettingv1.Clause {
	return []*flagsettingv1.Clause{{
		Attribute: "country",
		Operator:  flagsettingv1.Operator_OPERATOR_EQ,
		Values:    &flagsettingv1.Clause_StringValues{StringValues: &flagsettingv1.StringValues{Values: []string{"FR"}}},
	}}
}

// changeLogFixture is a store at version 3 holding "checkout", enabled, with
// two rules that both match FR users: r1 (serve 1) then r2 (serve 0). The
// first matching rule wins, so the evaluation reason tells rule order apart.
type changeLogFixture struct {
	s      *store
	flagID uuid.UUID
	r1, r2 uuid.UUID
}

func newChangeLogFixture(t *testing.T) changeLogFixture {
	t.Helper()
	f := changeLogFixture{s: newStore(), flagID: uuid.New(), r1: uuid.New(), r2: uuid.New()}
	err := f.s.applySnapshot(&sdkv1.Snapshot{
		Version:         3,
		EnvironmentName: "prod",
		Data: map[string]*sdkv1.FlagSetting{
			"checkout": {
				Id:          f.flagID.String(),
				Salt:        "salt-1",
				Enabled:     true,
				Fallthrough: 0,
				Rules: []*sdkv1.Rule{
					{Id: f.r1.String(), Serve: 1, Clauses: frClause()},
					{Id: f.r2.String(), Serve: 0, Clauses: frClause()},
				},
			},
		},
	})
	if err != nil {
		t.Fatalf("applySnapshot(): %v", err)
	}
	return f
}

// eval evaluates key for a French user and gives whether it's on and why.
func eval(t *testing.T, s *store, key string) (bool, string) {
	t.Helper()
	cfg, ok := s.flagConfigs[key]
	if !ok {
		t.Fatalf("flag %q missing from store", key)
	}
	on, reason, err := evaluator.Evaluate(cfg, map[string][]any{"user_key": {"user-1"}, "country": {"FR"}})
	if err != nil {
		t.Fatalf("Evaluate(%q): %v", key, err)
	}
	return on, reason
}

func entry(version int64, action any) *sdkv1.ChangeLog {
	l := &sdkv1.ChangeLog{Id: uuid.New().String(), TargetVersion: version}
	switch a := action.(type) {
	case *sdkv1.EnvironmentDeleted:
		l.Action = &sdkv1.ChangeLog_EnvironmentDeleted{EnvironmentDeleted: a}
	case *sdkv1.FlagCreated:
		l.Action = &sdkv1.ChangeLog_FlagCreated{FlagCreated: a}
	case *sdkv1.FlagUpdated:
		l.Action = &sdkv1.ChangeLog_FlagUpdated{FlagUpdated: a}
	case *sdkv1.FlagDeleted:
		l.Action = &sdkv1.ChangeLog_FlagDeleted{FlagDeleted: a}
	case *sdkv1.FlagArchived:
		l.Action = &sdkv1.ChangeLog_FlagArchived{FlagArchived: a}
	case *sdkv1.FlagUnarchived:
		l.Action = &sdkv1.ChangeLog_FlagUnarchived{FlagUnarchived: a}
	case *sdkv1.SettingUpdated:
		l.Action = &sdkv1.ChangeLog_SettingUpdated{SettingUpdated: a}
	case *sdkv1.RuleCreated:
		l.Action = &sdkv1.ChangeLog_RuleCreated{RuleCreated: a}
	case *sdkv1.RuleUpdated:
		l.Action = &sdkv1.ChangeLog_RuleUpdated{RuleUpdated: a}
	case *sdkv1.RuleDeleted:
		l.Action = &sdkv1.ChangeLog_RuleDeleted{RuleDeleted: a}
	case *sdkv1.RulePositionChanged:
		l.Action = &sdkv1.ChangeLog_RulePositionChanged{RulePositionChanged: a}
	}
	return l
}

func batch(items ...*sdkv1.ChangeLog) *sdkv1.ChangeLogs {
	return &sdkv1.ChangeLogs{Items: items}
}

// Every action applies on top of the snapshot and moves the store to the
// entry's target version.
func TestApplyChangeLogsActions(t *testing.T) {
	newRule := uuid.New()

	tests := map[string]struct {
		action func(f changeLogFixture) any
		check  func(t *testing.T, f changeLogFixture)
	}{
		"flag-created adds the flag": {
			action: func(f changeLogFixture) any {
				return &sdkv1.FlagCreated{Id: uuid.New().String(), Key: "search", Salt: "s", Enabled: true, Fallthrough: 1}
			},
			check: func(t *testing.T, f changeLogFixture) {
				if on, reason := eval(t, f.s, "search"); !on || reason != evaluator.FallthroughReason {
					t.Errorf("search = (%v, %q), want (true, fallthrough)", on, reason)
				}
			},
		},
		"flag-updated renames the flag": {
			action: func(f changeLogFixture) any { return &sdkv1.FlagUpdated{OldKey: "checkout", NewKey: "checkout-v2"} },
			check: func(t *testing.T, f changeLogFixture) {
				if _, ok := f.s.flagConfigs["checkout"]; ok {
					t.Error("old key checkout still present")
				}
				if _, reason := eval(t, f.s, "checkout-v2"); reason != evaluator.RuleMatchReason+f.r1.String() {
					t.Errorf("renamed flag lost its rules: reason %q", reason)
				}
			},
		},
		"flag-deleted removes the flag": {
			action: func(f changeLogFixture) any { return &sdkv1.FlagDeleted{Key: "checkout"} },
			check: func(t *testing.T, f changeLogFixture) {
				if _, ok := f.s.flagConfigs["checkout"]; ok {
					t.Error("checkout still present after flag-deleted")
				}
			},
		},
		"flag-archived keeps the flag and evaluates off": {
			action: func(f changeLogFixture) any { return &sdkv1.FlagArchived{Key: "checkout"} },
			check: func(t *testing.T, f changeLogFixture) {
				if on, reason := eval(t, f.s, "checkout"); on || reason != evaluator.FlagArchived {
					t.Errorf("checkout = (%v, %q), want (false, %q)", on, reason, evaluator.FlagArchived)
				}
			},
		},
		"flag-unarchived keeps the flag": {
			action: func(f changeLogFixture) any { return &sdkv1.FlagUnarchived{Key: "checkout"} },
			check: func(t *testing.T, f changeLogFixture) {
				if _, ok := f.s.flagConfigs["checkout"]; !ok {
					t.Error("checkout missing after flag-unarchived")
				}
			},
		},
		"setting-updated switches the flag off": {
			action: func(f changeLogFixture) any {
				return &sdkv1.SettingUpdated{FlagKey: "checkout", Enabled: false, Fallthrough: 0.5}
			},
			check: func(t *testing.T, f changeLogFixture) {
				if on, reason := eval(t, f.s, "checkout"); on || reason != evaluator.MasterSwitchReason {
					t.Errorf("checkout = (%v, %q), want (false, master_switch)", on, reason)
				}
			},
		},
		"rule-created at position 0 goes first": {
			action: func(f changeLogFixture) any {
				return &sdkv1.RuleCreated{Id: newRule.String(), FlagKey: "checkout", Serve: 1, Clauses: frClause(), NewPosition: 0}
			},
			check: func(t *testing.T, f changeLogFixture) {
				if _, reason := eval(t, f.s, "checkout"); reason != evaluator.RuleMatchReason+newRule.String() {
					t.Errorf("reason %q, want the new rule first", reason)
				}
			},
		},
		"rule-created at the end goes last": {
			action: func(f changeLogFixture) any {
				return &sdkv1.RuleCreated{Id: newRule.String(), FlagKey: "checkout", Serve: 1, Clauses: frClause(), NewPosition: 2}
			},
			check: func(t *testing.T, f changeLogFixture) {
				if _, reason := eval(t, f.s, "checkout"); reason != evaluator.RuleMatchReason+f.r1.String() {
					t.Errorf("reason %q, want r1 still first after appending", reason)
				}
			},
		},
		"rule-updated changes the rule in place": {
			action: func(f changeLogFixture) any {
				return &sdkv1.RuleUpdated{FlagKey: "checkout", Serve: 0, Clauses: frClause(), NewPosition: 0}
			},
			check: func(t *testing.T, f changeLogFixture) {
				if on, reason := eval(t, f.s, "checkout"); on || reason != evaluator.RuleMatchReason+f.r1.String() {
					t.Errorf("checkout = (%v, %q), want (false, r1)", on, reason)
				}
			},
		},
		"rule-deleted removes the rule": {
			action: func(f changeLogFixture) any { return &sdkv1.RuleDeleted{FlagKey: "checkout", NewPosition: 0} },
			check: func(t *testing.T, f changeLogFixture) {
				if _, reason := eval(t, f.s, "checkout"); reason != evaluator.RuleMatchReason+f.r2.String() {
					t.Errorf("reason %q, want r2 first after deleting r1", reason)
				}
			},
		},
		"rule-position-changed moves the rule": {
			action: func(f changeLogFixture) any {
				return &sdkv1.RulePositionChanged{FlagKey: "checkout", OldPosition: 1, NewPosition: 0}
			},
			check: func(t *testing.T, f changeLogFixture) {
				if _, reason := eval(t, f.s, "checkout"); reason != evaluator.RuleMatchReason+f.r2.String() {
					t.Errorf("reason %q, want r2 first after moving it", reason)
				}
			},
		},
		"rule-created in the middle goes between": {
			action: func(f changeLogFixture) any {
				return &sdkv1.RuleCreated{Id: newRule.String(), FlagKey: "checkout", Serve: 1, Clauses: frClause(), NewPosition: 1}
			},
			check: func(t *testing.T, f changeLogFixture) {
				// Deleting r1 shows which rule sits right after it.
				if err := f.s.applyChangeLogs(batch(entry(5, &sdkv1.RuleDeleted{FlagKey: "checkout", NewPosition: 0}))); err != nil {
					t.Fatalf("applyChangeLogs(): %v", err)
				}
				if _, reason := eval(t, f.s, "checkout"); reason != evaluator.RuleMatchReason+newRule.String() {
					t.Errorf("reason %q, want the new rule second", reason)
				}
			},
		},
	}

	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			f := newChangeLogFixture(t)
			if err := f.s.applyChangeLogs(batch(entry(4, test.action(f)))); err != nil {
				t.Fatalf("applyChangeLogs(): %v", err)
			}
			if f.s.version != 4 {
				t.Errorf("version = %d, want 4", f.s.version)
			}
			test.check(t, f)
		})
	}
}

// A batch of several entries applies them in order, each one target version
// after the last.
func TestApplyChangeLogsMultiEntryBatch(t *testing.T) {
	f := newChangeLogFixture(t)
	err := f.s.applyChangeLogs(batch(
		entry(4, &sdkv1.FlagCreated{Id: uuid.New().String(), Key: "search", Salt: "s", Enabled: true}),
		entry(5, &sdkv1.SettingUpdated{FlagKey: "search", Enabled: false}),
		entry(6, &sdkv1.FlagUpdated{OldKey: "search", NewKey: "search-v2"}),
	))
	if err != nil {
		t.Fatalf("applyChangeLogs(): %v", err)
	}
	if f.s.version != 6 {
		t.Errorf("version = %d, want 6", f.s.version)
	}
	if on, reason := eval(t, f.s, "search-v2"); on || reason != evaluator.MasterSwitchReason {
		t.Errorf("search-v2 = (%v, %q), want (false, master_switch)", on, reason)
	}
}

// A batch that can't apply in full leaves the store as it was: no entry of it
// shows, and the version doesn't move.
func TestApplyChangeLogsAllOrNothing(t *testing.T) {
	tests := map[string]*sdkv1.ChangeLogs{
		"version gap": batch(
			entry(5, &sdkv1.FlagDeleted{Key: "checkout"}),
		),
		"stale version": batch(
			entry(3, &sdkv1.FlagDeleted{Key: "checkout"}),
		),
		"later entry targets a missing flag": batch(
			entry(4, &sdkv1.FlagDeleted{Key: "checkout"}),
			entry(5, &sdkv1.SettingUpdated{FlagKey: "missing", Enabled: true}),
		),
		"later entry has an out-of-range position": batch(
			entry(4, &sdkv1.SettingUpdated{FlagKey: "checkout", Enabled: false}),
			entry(5, &sdkv1.RuleDeleted{FlagKey: "checkout", NewPosition: 9}),
		),
		"later entry fails to parse": batch(
			entry(4, &sdkv1.FlagDeleted{Key: "checkout"}),
			entry(5, &sdkv1.FlagCreated{Id: "not-a-uuid", Key: "x", Salt: "s"}),
		),
	}
	for name, logs := range tests {
		t.Run(name, func(t *testing.T) {
			f := newChangeLogFixture(t)
			if err := f.s.applyChangeLogs(logs); err == nil {
				t.Fatal("applyChangeLogs() = nil, want error")
			}
			if f.s.version != 3 {
				t.Errorf("version = %d after a failed batch, want 3", f.s.version)
			}
			if on, reason := eval(t, f.s, "checkout"); !on || reason != evaluator.RuleMatchReason+f.r1.String() {
				t.Errorf("checkout = (%v, %q) after a failed batch, want it untouched", on, reason)
			}
		})
	}
}

// Readers evaluating under the read lock never race with batches applied
// alongside them.
func TestApplyChangeLogsConcurrentReads(t *testing.T) {
	f := newChangeLogFixture(t)
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 100 {
				f.s.rwmux.RLock()
				_ = f.s.flagConfigs["checkout"]
				f.s.rwmux.RUnlock()
			}
		})
	}
	for v := int64(4); v < 24; v++ {
		if err := f.s.applyChangeLogs(batch(entry(v, &sdkv1.SettingUpdated{FlagKey: "checkout", Enabled: v%2 == 0}))); err != nil {
			t.Fatalf("applyChangeLogs(v=%d): %v", v, err)
		}
	}
	wg.Wait()
}

// A deleted environment is reported as errEnvironmentDeleted, and nothing from
// its batch shows.
func TestApplyChangeLogsEnvironmentDeleted(t *testing.T) {
	f := newChangeLogFixture(t)
	err := f.s.applyChangeLogs(batch(
		entry(4, &sdkv1.FlagDeleted{Key: "checkout"}),
		entry(5, &sdkv1.EnvironmentDeleted{}),
	))
	if !errors.Is(err, ErrEnvironmentDeleted) {
		t.Fatalf("applyChangeLogs() = %v, want errEnvironmentDeleted", err)
	}
	if _, ok := f.s.flagConfigs["checkout"]; !ok || f.s.version != 3 {
		t.Errorf("store changed: checkout present = %v, version = %d", ok, f.s.version)
	}
}

func TestApplyChangeLogsEmpty(t *testing.T) {
	for name, logs := range map[string]*sdkv1.ChangeLogs{"nil": nil, "no items": batch()} {
		t.Run(name, func(t *testing.T) {
			f := newChangeLogFixture(t)
			if err := f.s.applyChangeLogs(logs); err != nil {
				t.Fatalf("applyChangeLogs(): %v", err)
			}
			if f.s.version != 3 {
				t.Errorf("version = %d, want 3", f.s.version)
			}
		})
	}
}

// Each entry is valid in version but can't be parsed or applied.
func TestApplyChangeLogsRejects(t *testing.T) {
	id := uuid.New().String()
	badClauses := []*flagsettingv1.Clause{{Attribute: "country", Operator: flagsettingv1.Operator_OPERATOR_EQ}}

	tests := map[string]any{
		"unknown action":                   nil,
		"create existing flag":             &sdkv1.FlagCreated{Id: id, Key: "checkout", Salt: "s"},
		"create flag without salt":         &sdkv1.FlagCreated{Id: id, Key: "x"},
		"create flag with bad fallthrough": &sdkv1.FlagCreated{Id: id, Key: "x", Salt: "s", Fallthrough: 2},
		"rename missing flag":              &sdkv1.FlagUpdated{OldKey: "missing", NewKey: "x"},
		"delete missing flag":              &sdkv1.FlagDeleted{Key: "missing"},
		"archive missing flag":             &sdkv1.FlagArchived{Key: "missing"},
		"unarchive missing flag":           &sdkv1.FlagUnarchived{Key: "missing"},
		"setting with bad fallthrough":     &sdkv1.SettingUpdated{FlagKey: "checkout", Fallthrough: 2},
		"rule with bad id":                 &sdkv1.RuleCreated{Id: "nope", FlagKey: "checkout", Clauses: frClause()},
		"rule with bad clause":             &sdkv1.RuleCreated{Id: id, FlagKey: "checkout", Clauses: badClauses},
		"rule update with bad clause":      &sdkv1.RuleUpdated{FlagKey: "checkout", Clauses: badClauses},
		"rule for missing flag":            &sdkv1.RuleCreated{Id: id, FlagKey: "missing", Clauses: frClause()},
		"rule update out of range":         &sdkv1.RuleUpdated{FlagKey: "checkout", Clauses: frClause(), NewPosition: 9},
		"rule move out of range":           &sdkv1.RulePositionChanged{FlagKey: "checkout", OldPosition: 0, NewPosition: 9},
	}
	for name, action := range tests {
		t.Run(name, func(t *testing.T) {
			f := newChangeLogFixture(t)
			if err := f.s.applyChangeLogs(batch(entry(4, action))); err == nil {
				t.Fatal("applyChangeLogs() = nil, want error")
			}
			if f.s.version != 3 {
				t.Errorf("version = %d, want 3", f.s.version)
			}
		})
	}
}
