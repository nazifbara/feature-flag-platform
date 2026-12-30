package sdk

import (
	"sync"
	"testing"
	"uuid"

	"github.com/nazifbara/feature-flag-platform/evaluator"
	flagsettingv1 "github.com/nazifbara/feature-flag-platform/gen/go/ffp/flagsetting/v1"
	sdkv1 "github.com/nazifbara/feature-flag-platform/gen/go/ffp/sdk/v1"
)

func sampleSnapshot(version int64, envName, flagKey string, flagID, ruleID uuid.UUID, enabled bool) *sdkv1.Snapshot {
	return &sdkv1.Snapshot{
		Version:         version,
		EnvironmentName: envName,
		Data: map[string]*sdkv1.FlagSetting{
			flagKey: {
				Id:          flagID.String(),
				Salt:        "salt-1",
				Enabled:     enabled,
				Fallthrough: 0.0,
				Rules: []*sdkv1.Rule{
					{
						Id:    ruleID.String(),
						Serve: 1.0,
						Clauses: []*flagsettingv1.Clause{
							{
								Attribute: "country",
								Operator:  flagsettingv1.Operator_OPERATOR_EQ,
								Values:    &flagsettingv1.Clause_StringValues{StringValues: &flagsettingv1.StringValues{Values: []string{"FR"}}},
							},
							{
								Attribute: "beta",
								Operator:  flagsettingv1.Operator_OPERATOR_EQ,
								Values:    &flagsettingv1.Clause_BoolValues{BoolValues: &flagsettingv1.BoolValues{Values: []bool{true}}},
							},
							{
								Attribute: "age",
								Operator:  flagsettingv1.Operator_OPERATOR_GTE,
								Values:    &flagsettingv1.Clause_NumberValues{NumberValues: &flagsettingv1.NumberValues{Values: []float64{18}}},
							},
						},
					},
				},
			},
		},
	}
}

// applySnapshot parses flags, rules, and all three clause kinds into runnable
// evaluator.FlagConfigs, updates version and environmentName, and replaces
// stale flags from earlier snapshots.
func TestApplySnapshot(t *testing.T) {
	t.Run("applies flags, rules, and all clause kinds", func(t *testing.T) {
		s := newStore()
		flagID, ruleID := uuid.New(), uuid.New()
		if err := s.applySnapshot(sampleSnapshot(3, "prod", "checkout", flagID, ruleID, true)); err != nil {
			t.Fatalf("applySnapshot(): %v", err)
		}
		if s.version != 3 || s.environmentName != "prod" {
			t.Fatalf("store metadata = (version=%d, env=%q), want (3, prod)", s.version, s.environmentName)
		}

		cfg, ok := s.flagConfigs["checkout"]
		if !ok {
			t.Fatal("checkout flag missing after applySnapshot")
		}

		on, reason, err := evaluator.Evaluate(cfg, map[string][]any{
			"user_key": {"user-1"},
			"country":  {"FR"},
			"beta":     {true},
			"age":      {float64(21)},
		})
		if err != nil {
			t.Fatalf("Evaluate(): %v", err)
		}
		if !on || reason != evaluator.RuleMatchReason+ruleID.String() {
			t.Fatalf("Evaluate() = (%v, %q), want (true, %q)", on, reason, evaluator.RuleMatchReason+ruleID.String())
		}

		// Non-matching user falls through to 0.0 -> off.
		on, reason, err = evaluator.Evaluate(cfg, map[string][]any{
			"user_key": {"user-1"},
			"country":  {"US"},
			"beta":     {true},
			"age":      {float64(21)},
		})
		if err != nil {
			t.Fatalf("Evaluate(): %v", err)
		}
		if on || reason != evaluator.FallthroughReason {
			t.Fatalf("Evaluate() = (%v, %q), want (false, %q)", on, reason, evaluator.FallthroughReason)
		}
	})

	t.Run("preserves archived state from snapshot", func(t *testing.T) {
		s := newStore()
		snap := sampleSnapshot(3, "prod", "checkout", uuid.New(), uuid.New(), true)
		snap.Data["checkout"].Archived = true
		if err := s.applySnapshot(snap); err != nil {
			t.Fatalf("applySnapshot(): %v", err)
		}
		on, reason, err := evaluator.Evaluate(s.flagConfigs["checkout"], map[string][]any{
			"user_key": {"user-1"},
			"country":  {"FR"},
			"beta":     {true},
			"age":      {float64(21)},
		})
		if err != nil {
			t.Fatalf("Evaluate(): %v", err)
		}
		if on || reason != evaluator.FlagArchived {
			t.Fatalf("Evaluate() = (%v, %q), want (false, %q)", on, reason, evaluator.FlagArchived)
		}
	})

	t.Run("replaces previous snapshot and removes deleted flags", func(t *testing.T) {
		s := newStore()
		if err := s.applySnapshot(sampleSnapshot(3, "prod", "old-flag", uuid.New(), uuid.New(), true)); err != nil {
			t.Fatalf("first applySnapshot(): %v", err)
		}
		if err := s.applySnapshot(sampleSnapshot(7, "production", "new-flag", uuid.New(), uuid.New(), false)); err != nil {
			t.Fatalf("second applySnapshot(): %v", err)
		}
		if s.version != 7 || s.environmentName != "production" {
			t.Errorf("store metadata = (version=%d, env=%q), want (7, production)", s.version, s.environmentName)
		}
		if _, exists := s.flagConfigs["old-flag"]; exists {
			t.Error("old-flag lingered after replacement snapshot")
		}
		if _, exists := s.flagConfigs["new-flag"]; !exists {
			t.Error("new-flag missing after replacement snapshot")
		}
	})

	// A malformed snapshot must not wipe or partially overwrite a previously
	// healthy flag set.
	t.Run("keeps previous state intact when a new snapshot is malformed", func(t *testing.T) {
		s := newStore()
		flagID, ruleID := uuid.New(), uuid.New()
		if err := s.applySnapshot(sampleSnapshot(3, "prod", "checkout", flagID, ruleID, true)); err != nil {
			t.Fatalf("initial applySnapshot(): %v", err)
		}

		bad := &sdkv1.Snapshot{
			Version:         4,
			EnvironmentName: "broken",
			Data: map[string]*sdkv1.FlagSetting{
				"good-flag": {Id: uuid.New().String(), Salt: "s", Enabled: true},
				"bad-flag":  {Id: "not-a-uuid", Salt: "s", Enabled: true},
			},
		}
		if err := s.applySnapshot(bad); err == nil {
			t.Fatal("applySnapshot(bad) = nil, want error")
		}

		if s.version != 3 || s.environmentName != "prod" {
			t.Fatalf("store metadata changed on failed applySnapshot: got (version=%d, env=%q)", s.version, s.environmentName)
		}
		if _, ok := s.flagConfigs["checkout"]; !ok {
			t.Fatal("previous checkout flag was wiped by failed applySnapshot")
		}
		if _, ok := s.flagConfigs["good-flag"]; ok {
			t.Fatal("failed applySnapshot partially applied good-flag")
		}
	})

	t.Run("nil snapshot does not panic", func(t *testing.T) {
		s := newStore()
		if err := s.applySnapshot(nil); err != nil {
			t.Fatalf("applySnapshot(nil): %v", err)
		}
	})

	t.Run("rejects unknown operator or missing clause values", func(t *testing.T) {
		s := newStore()
		tests := map[string]*flagsettingv1.Clause{
			"unspecified operator": {
				Attribute: "country",
				Operator:  flagsettingv1.Operator_OPERATOR_UNSPECIFIED,
				Values:    &flagsettingv1.Clause_StringValues{StringValues: &flagsettingv1.StringValues{Values: []string{"FR"}}},
			},
			"missing values": {
				Attribute: "country",
				Operator:  flagsettingv1.Operator_OPERATOR_EQ,
			},
		}
		for name, clause := range tests {
			t.Run(name, func(t *testing.T) {
				snap := &sdkv1.Snapshot{
					Version: 1,
					Data: map[string]*sdkv1.FlagSetting{
						"checkout": {
							Id:   uuid.New().String(),
							Salt: "s",
							Rules: []*sdkv1.Rule{
								{Id: uuid.New().String(), Serve: 1, Clauses: []*flagsettingv1.Clause{clause}},
							},
						},
					},
				}
				if err := s.applySnapshot(snap); err == nil {
					t.Fatalf("applySnapshot(%s) = nil, want error", name)
				}
			})
		}
	})

	t.Run("concurrent reads during applySnapshot are race-free", func(t *testing.T) {
		s := newStore()
		snap := sampleSnapshot(3, "prod", "checkout", uuid.New(), uuid.New(), true)
		if err := s.applySnapshot(snap); err != nil {
			t.Fatalf("initial applySnapshot(): %v", err)
		}

		var wg sync.WaitGroup
		for range 8 {
			wg.Go(func() {
				for range 50 {
					s.rwmux.RLock()
					_ = s.flagConfigs["checkout"]
					s.rwmux.RUnlock()
				}
			})
		}
		for range 20 {
			if err := s.applySnapshot(snap); err != nil {
				t.Fatalf("applySnapshot(): %v", err)
			}
		}
		wg.Wait()
	})
}
