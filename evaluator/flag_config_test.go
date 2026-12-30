package evaluator

import (
	"math"
	"testing"
	"uuid"

	"github.com/google/go-cmp/cmp"
)

func TestNewFlagConfig(t *testing.T) {
	mustNewRule := func(serve float32, clauses ...Clause) Rule {
		r, err := NewRule(uuid.New(), clauses, serve)
		if err != nil {
			t.Fatalf("NewRule(): %v", err)
		}
		return r
	}
	country := mustNewRule(1, mustNewClause(t, "country", EqOp, StringClause, "BJ"))
	adults := mustNewRule(0.5, mustNewClause(t, "age", GteOp, NumberClause, 18.0))
	alice := "user-alice"
	bob := "user-bob"
	const salt = "s4lt"
	users := func(keys ...string) map[string]struct{} {
		m := make(map[string]struct{}, len(keys))
		for _, key := range keys {
			m[key] = struct{}{}
		}
		return m
	}

	tests := map[string]struct {
		salt      string
		id        uuid.UUID
		enabled   bool
		allowlist map[string]struct{}
		rules     []Rule
		fall      float32
		want      FlagConfig
		errStr    string
	}{
		"empty salt rejected": {
			salt:    "",
			id:      testFlagID,
			enabled: true,
			errStr:  "the flagSalt is required",
		},
		"zero id rejected": {
			salt:    salt,
			enabled: true,
			errStr:  "the flagID is required",
		},
		"salt checked before id": {
			enabled: true,
			errStr:  "the flagSalt is required",
		},
		"id checked before fall": {
			salt:    salt,
			enabled: true,
			fall:    2,
			errStr:  "the flagID is required",
		},
		"id and salt kept as given": {
			salt:    " S4lt ",
			id:      testFlagID,
			enabled: true,
			want:    FlagConfig{id: testFlagID, salt: " S4lt ", enabled: true},
		},
		"negative fall rejected": {
			salt:    salt,
			id:      testFlagID,
			enabled: true,
			rules:   []Rule{country},
			fall:    -0.1,
			errStr:  "invalid fallthrough value: -0.100000",
		},
		"fall above 1 rejected": {
			salt:    salt,
			id:      testFlagID,
			enabled: true,
			rules:   []Rule{country},
			fall:    1.1,
			errStr:  "invalid fallthrough value: 1.100000",
		},
		"NaN fall rejected": {
			salt:    salt,
			id:      testFlagID,
			enabled: true,
			rules:   []Rule{country},
			fall:    float32(math.NaN()),
			errStr:  "invalid fallthrough value: NaN",
		},
		// The rules below aren't reachable through NewRule, so they're built by
		// hand.
		"rule with nil id rejected": {
			salt:    salt,
			id:      testFlagID,
			enabled: true,
			rules:   []Rule{country, {clauses: country.clauses, serve: 1}},
			fall:    0,
			errStr:  "rule with invalid id at index 1",
		},
		// A Rule with no clauses matches every user, so it would shadow the
		// rules after it.
		"rule with no clause rejected": {
			salt:    salt,
			id:      testFlagID,
			enabled: true,
			rules:   []Rule{country, {id: uuid.MustParse("0192e4a0-7b3c-7d4e-9f10-2a3b4c5d6e81"), serve: 1}, adults},
			fall:    0,
			errStr:  "rule with no clause at index 1",
		},
		"zero rule rejected on its id first": {
			salt:    salt,
			id:      testFlagID,
			enabled: true,
			rules:   []Rule{country, {}, adults},
			fall:    0,
			errStr:  "rule with invalid id at index 1",
		},
		"empty allowlist key rejected": {
			salt:      salt,
			id:        testFlagID,
			enabled:   true,
			allowlist: users(alice, ""),
			fall:      0,
			errStr:    "empty key in the allowlist map",
		},
		"fall checked before rules": {
			salt:    salt,
			id:      testFlagID,
			enabled: true,
			rules:   []Rule{{}},
			fall:    2,
			errStr:  "invalid fallthrough value: 2.000000",
		},

		// Both bounds of fall are inclusive.
		"fall 0 accepted": {
			salt:    salt,
			id:      testFlagID,
			enabled: true,
			rules:   []Rule{country},
			fall:    0,
			want:    FlagConfig{id: testFlagID, salt: salt, enabled: true, rules: []Rule{country}, fall: 0},
		},
		"fall 1 accepted": {
			salt:    salt,
			id:      testFlagID,
			enabled: true,
			rules:   []Rule{country},
			fall:    1,
			want:    FlagConfig{id: testFlagID, salt: salt, enabled: true, rules: []Rule{country}, fall: 1},
		},
		"partial fall accepted": {
			salt:      salt,
			id:        testFlagID,
			enabled:   true,
			allowlist: users(alice),
			rules:     []Rule{country},
			fall:      0.1,
			want:      FlagConfig{id: testFlagID, salt: salt, enabled: true, allowlist: users(alice), rules: []Rule{country}, fall: 0.1},
		},
		"disabled flag keeps its settings": {
			salt:      salt,
			id:        testFlagID,
			enabled:   false,
			allowlist: users(alice),
			rules:     []Rule{country},
			fall:      0.1,
			want:      FlagConfig{id: testFlagID, salt: salt, enabled: false, allowlist: users(alice), rules: []Rule{country}, fall: 0.1},
		},
		// Rules are evaluated in order, so the order given must be kept.
		"rules keep their order": {
			salt:      salt,
			id:        testFlagID,
			enabled:   true,
			allowlist: users(alice, bob),
			rules:     []Rule{adults, country},
			fall:      0.5,
			want:      FlagConfig{id: testFlagID, salt: salt, enabled: true, allowlist: users(alice, bob), rules: []Rule{adults, country}, fall: 0.5},
		},
		"no allowlist or rules, only fall": {
			salt:    salt,
			id:      testFlagID,
			enabled: true,
			fall:    1,
			want:    FlagConfig{id: testFlagID, salt: salt, enabled: true, fall: 1},
		},
	}

	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			got, err := NewFlagConfig(tc.enabled, tc.salt, tc.id, tc.allowlist, tc.rules, tc.fall)
			if tc.errStr != "" {
				if err == nil || err.Error() != tc.errStr {
					t.Fatalf("NewFlagConfig() error = %v, want %q", err, tc.errStr)
				}
				opt := cmp.AllowUnexported(FlagConfig{})
				if diff := cmp.Diff(FlagConfig{}, got, opt); diff != "" {
					t.Fatalf("NewFlagConfig() = %#v on error, want zero FlagConfig", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("NewFlagConfig() unexpected error: %v", err)
			}

			opt := cmp.AllowUnexported(FlagConfig{}, Rule{}, stringClause{}, numberClause{})
			if diff := cmp.Diff(tc.want, got, opt); diff != "" {
				t.Fatal(diff)
			}
		})
	}
}

func TestNewFlagConfigCopiesInputs(t *testing.T) {
	country, err := NewRule(uuid.New(), []Clause{mustNewClause(t, "country", EqOp, StringClause, "BJ")}, 1)
	if err != nil {
		t.Fatalf("NewRule(): %v", err)
	}
	adults, err := NewRule(uuid.New(), []Clause{mustNewClause(t, "age", GteOp, NumberClause, 18.0)}, 0.5)
	if err != nil {
		t.Fatalf("NewRule(): %v", err)
	}
	alice := "user-alice"
	bob := "user-bob"

	allowlist := map[string]struct{}{alice: {}}
	rules := []Rule{country}
	cfg, err := NewFlagConfig(true, "s4lt", testFlagID, allowlist, rules, 0)
	if err != nil {
		t.Fatalf("NewFlagConfig() unexpected error: %v", err)
	}
	allowlist[bob] = struct{}{}
	rules[0] = adults

	if diff := cmp.Diff(map[string]struct{}{alice: {}}, cfg.allowlist); diff != "" {
		t.Errorf("allowlist changed after caller modified its map:\n%s", diff)
	}
	opt := cmp.AllowUnexported(Rule{}, stringClause{}, numberClause{})
	if diff := cmp.Diff([]Rule{country}, cfg.rules, opt); diff != "" {
		t.Errorf("rules changed after caller modified its slice:\n%s", diff)
	}
}

func TestFlagConfigRuleMutations(t *testing.T) {
	clause := func(val string) []Clause {
		return []Clause{mustNewClause(t, "country", EqOp, StringClause, val)}
	}
	mustRule := func(val string, serve float32) Rule {
		r, err := NewRule(uuid.New(), clause(val), serve)
		if err != nil {
			t.Fatalf("NewRule(%s): %v", val, err)
		}
		return r
	}
	ruleIDs := func(cfg FlagConfig) []uuid.UUID {
		ids := make([]uuid.UUID, len(cfg.rules))
		for i, r := range cfg.rules {
			ids[i] = r.id
		}
		return ids
	}

	rA := mustRule("A", 0.1)
	rB := mustRule("B", 0.2)
	rC := mustRule("C", 0.3)
	rD := mustRule("D", 0.4)
	rNewID := uuid.New()

	base, err := NewFlagConfig(true, "s4lt", testFlagID, nil, []Rule{rA, rB, rC}, 0.5)
	if err != nil {
		t.Fatalf("NewFlagConfig(): %v", err)
	}

	t.Run("InsertRule inserts at beginning, middle, and end without overwriting", func(t *testing.T) {
		tests := map[string]struct {
			pos  int
			want []uuid.UUID
		}{
			"at start":  {0, []uuid.UUID{rNewID, rA.id, rB.id, rC.id}},
			"in middle": {1, []uuid.UUID{rA.id, rNewID, rB.id, rC.id}},
			"at end":    {3, []uuid.UUID{rA.id, rB.id, rC.id, rNewID}},
		}
		for name, tc := range tests {
			t.Run(name, func(t *testing.T) {
				got, err := base.InsertRule(rNewID, clause("X"), 0.9, tc.pos)
				if err != nil {
					t.Fatalf("InsertRule(pos=%d): %v", tc.pos, err)
				}
				if diff := cmp.Diff(tc.want, ruleIDs(got)); diff != "" {
					t.Errorf("InsertRule(pos=%d) ids mismatch (-want +got):\n%s", tc.pos, diff)
				}
				// Original FlagConfig must stay untouched.
				if diff := cmp.Diff([]uuid.UUID{rA.id, rB.id, rC.id}, ruleIDs(base)); diff != "" {
					t.Errorf("base mutated by InsertRule:\n%s", diff)
				}
			})
		}
	})

	t.Run("InsertRule into empty rules at position 0", func(t *testing.T) {
		empty, err := NewFlagConfig(true, "s4lt", testFlagID, nil, nil, 0)
		if err != nil {
			t.Fatalf("NewFlagConfig(): %v", err)
		}
		got, err := empty.InsertRule(rNewID, clause("X"), 0.5, 0)
		if err != nil {
			t.Fatalf("InsertRule(0): %v", err)
		}
		if diff := cmp.Diff([]uuid.UUID{rNewID}, ruleIDs(got)); diff != "" {
			t.Errorf("InsertRule(0) on empty rules (-want +got):\n%s", diff)
		}
	})

	t.Run("InsertRule rejects out-of-range positions", func(t *testing.T) {
		for _, pos := range []int{-1, 4} {
			if _, err := base.InsertRule(rNewID, clause("X"), 0.5, pos); err == nil {
				t.Errorf("InsertRule(pos=%d) = nil error, want out-of-range error", pos)
			}
		}
	})

	t.Run("MoveRule shifts intervening rules instead of swapping", func(t *testing.T) {
		four, err := NewFlagConfig(true, "s4lt", testFlagID, nil, []Rule{rA, rB, rC, rD}, 0.5)
		if err != nil {
			t.Fatalf("NewFlagConfig(): %v", err)
		}
		tests := map[string]struct {
			oldPos, newPos int
			want           []uuid.UUID
		}{
			"move last to first":  {3, 0, []uuid.UUID{rD.id, rA.id, rB.id, rC.id}},
			"move first to last":  {0, 3, []uuid.UUID{rB.id, rC.id, rD.id, rA.id}},
			"move middle forward": {1, 2, []uuid.UUID{rA.id, rC.id, rB.id, rD.id}},
			"move to same spot":   {2, 2, []uuid.UUID{rA.id, rB.id, rC.id, rD.id}},
		}
		for name, tc := range tests {
			t.Run(name, func(t *testing.T) {
				got, err := four.MoveRule(tc.oldPos, tc.newPos)
				if err != nil {
					t.Fatalf("MoveRule(%d, %d): %v", tc.oldPos, tc.newPos, err)
				}
				if diff := cmp.Diff(tc.want, ruleIDs(got)); diff != "" {
					t.Errorf("MoveRule(%d, %d) ids mismatch (-want +got):\n%s", tc.oldPos, tc.newPos, diff)
				}
				if diff := cmp.Diff([]uuid.UUID{rA.id, rB.id, rC.id, rD.id}, ruleIDs(four)); diff != "" {
					t.Errorf("original mutated by MoveRule:\n%s", diff)
				}
			})
		}
	})

	t.Run("DeleteRule removes the rule and shrinks len", func(t *testing.T) {
		tests := map[string]struct {
			pos  int
			want []uuid.UUID
		}{
			"first":  {0, []uuid.UUID{rB.id, rC.id}},
			"middle": {1, []uuid.UUID{rA.id, rC.id}},
			"last":   {2, []uuid.UUID{rA.id, rB.id}},
		}
		for name, tc := range tests {
			t.Run(name, func(t *testing.T) {
				got, err := base.DeleteRule(tc.pos)
				if err != nil {
					t.Fatalf("DeleteRule(%d): %v", tc.pos, err)
				}
				if diff := cmp.Diff(tc.want, ruleIDs(got)); diff != "" {
					t.Errorf("DeleteRule(%d) ids mismatch (-want +got):\n%s", tc.pos, diff)
				}
				if diff := cmp.Diff([]uuid.UUID{rA.id, rB.id, rC.id}, ruleIDs(base)); diff != "" {
					t.Errorf("base mutated by DeleteRule:\n%s", diff)
				}
			})
		}
	})

	t.Run("DeleteRule rejects out-of-range positions", func(t *testing.T) {
		for _, pos := range []int{-1, 3} {
			if _, err := base.DeleteRule(pos); err == nil {
				t.Errorf("DeleteRule(pos=%d) = nil error, want error", pos)
			}
		}
	})

	t.Run("WithSetting updates enabled and fallthrough and rejects invalid fall", func(t *testing.T) {
		got, err := base.WithSetting(0.75, false)
		if err != nil {
			t.Fatalf("WithSetting(): %v", err)
		}
		if got.enabled != false || got.fall != 0.75 {
			t.Errorf("WithSetting() = (enabled=%v, fall=%v), want (false, 0.75)", got.enabled, got.fall)
		}
		if base.enabled != true || base.fall != 0.5 {
			t.Errorf("base mutated by WithSetting: (enabled=%v, fall=%v)", base.enabled, base.fall)
		}
		for _, badFall := range []float32{-0.1, 1.1, float32(math.NaN())} {
			if _, err := base.WithSetting(badFall, true); err == nil {
				t.Errorf("WithSetting(%v) = nil error, want error", badFall)
			}
		}
	})

	t.Run("UpdateRule preserves rule ID and updates clauses and serve", func(t *testing.T) {
		newClauses := clause("UPDATED")
		got, err := base.UpdateRule(newClauses, 0.9, 1)
		if err != nil {
			t.Fatalf("UpdateRule(pos=1): %v", err)
		}
		if got.rules[1].id != rB.id {
			t.Errorf("UpdateRule changed rule ID from %s to %s", rB.id, got.rules[1].id)
		}
		if got.rules[1].serve != 0.9 {
			t.Errorf("UpdateRule serve = %v, want 0.9", got.rules[1].serve)
		}
		if base.rules[1].serve != 0.2 {
			t.Errorf("base mutated by UpdateRule: serve = %v", base.rules[1].serve)
		}
		for _, pos := range []int{-1, 3} {
			if _, err := base.UpdateRule(newClauses, 0.5, pos); err == nil {
				t.Errorf("UpdateRule(pos=%d) = nil error, want error", pos)
			}
		}
		if _, err := base.UpdateRule(nil, 0.5, 1); err == nil {
			t.Error("UpdateRule(nil clauses) = nil error, want error")
		}
		if _, err := base.UpdateRule(newClauses, 1.5, 1); err == nil {
			t.Error("UpdateRule(serve=1.5) = nil error, want error")
		}
	})

	t.Run("Archive and Unarchive toggle archived without mutating base", func(t *testing.T) {
		archived := base.Archive()
		if !archived.archived {
			t.Fatal("Archive() did not mark config archived")
		}
		if base.archived {
			t.Fatal("base mutated by Archive()")
		}
		on, reason, err := Evaluate(archived, map[string][]any{"user_key": {"alice"}})
		if err != nil || on || reason != FlagArchived {
			t.Errorf("Evaluate(archived) = (%v, %q, %v), want (false, %q, nil)", on, reason, err, FlagArchived)
		}

		unarchived := archived.Unarchive()
		if unarchived.archived {
			t.Fatal("Unarchive() did not clear archived")
		}
		if !archived.archived {
			t.Fatal("archived mutated by Unarchive()")
		}
		_, reason, err = Evaluate(unarchived, map[string][]any{"user_key": {"alice"}, "country": {"A"}})
		if err != nil || reason != RuleMatchReason+rA.id.String() {
			t.Errorf("Evaluate(unarchived) = (_, %q, %v), want (_, %q, nil)", reason, err, RuleMatchReason+rA.id.String())
		}
	})
}
