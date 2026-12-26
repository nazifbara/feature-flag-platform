package sdk

import (
	"fmt"
	"sync"
	"uuid"

	"github.com/nazifbara/feature-flag-platform/evaluator"
	flagsettingv1 "github.com/nazifbara/feature-flag-platform/gen/go/ffp/flagsetting/v1"
	sdkv1 "github.com/nazifbara/feature-flag-platform/gen/go/ffp/sdk/v1"
)

// protoOperators maps the API's clause operators to the names evaluator
// expects.
var protoOperators = map[flagsettingv1.Operator]string{
	flagsettingv1.Operator_OPERATOR_EQ:  evaluator.EqOp,
	flagsettingv1.Operator_OPERATOR_NEQ: evaluator.NeqOp,
	flagsettingv1.Operator_OPERATOR_GT:  evaluator.GtOp,
	flagsettingv1.Operator_OPERATOR_LT:  evaluator.LtOp,
	flagsettingv1.Operator_OPERATOR_GTE: evaluator.GteOp,
	flagsettingv1.Operator_OPERATOR_LTE: evaluator.LteOp,
	flagsettingv1.Operator_OPERATOR_STW: evaluator.StwOp,
	flagsettingv1.Operator_OPERATOR_EDW: evaluator.EdwOp,
	flagsettingv1.Operator_OPERATOR_CNT: evaluator.CntOp,
	flagsettingv1.Operator_OPERATOR_IL:  evaluator.IlOp,
}

// store holds the SDK's local flag configurations, environment name, and
// synced version in memory for concurrent evaluation.
type store struct {
	environmentName string
	version         int64
	flagConfigs     map[string]evaluator.FlagConfig
	rwmux           sync.RWMutex
}

// newStore returns an empty store ready for concurrent use.
func newStore() *store {
	return &store{
		flagConfigs: make(map[string]evaluator.FlagConfig),
		rwmux:       sync.RWMutex{},
	}
}

// applySnapshot atomically replaces the store's version, environment name, and
// local flag configurations with those in snapshot. If parsing fails, the
// existing state is left untouched.
func (s *store) applySnapshot(snapshot *sdkv1.Snapshot) error {
	if snapshot == nil {
		return nil
	}

	next := make(map[string]evaluator.FlagConfig, len(snapshot.Data))
	for key, setting := range snapshot.Data {
		if setting == nil {
			continue
		}
		flagID, err := uuid.Parse(setting.Id)
		if err != nil {
			return err
		}
		rules := make([]evaluator.Rule, len(setting.Rules))
		for i, rule := range setting.Rules {
			clauses := make([]evaluator.Clause, len(rule.Clauses))
			for i, c := range rule.Clauses {
				values := c.GetValues()
				if v, ok := values.(*flagsettingv1.Clause_StringValues); ok {
					clauses[i], err = evaluator.NewClause(c.Attribute, protoOperators[c.Operator], evaluator.StringClause, toAnySlice(v.StringValues.GetValues()))
					if err != nil {
						return err
					}
				} else if v, ok := values.(*flagsettingv1.Clause_BoolValues); ok {
					clauses[i], err = evaluator.NewClause(c.Attribute, protoOperators[c.Operator], evaluator.BooleanClause, toAnySlice(v.BoolValues.GetValues()))
					if err != nil {
						return err
					}
				} else if v, ok := values.(*flagsettingv1.Clause_NumberValues); ok {
					clauses[i], err = evaluator.NewClause(c.Attribute, protoOperators[c.Operator], evaluator.NumberClause, toAnySlice(v.NumberValues.GetValues()))
					if err != nil {
						return err
					}
				} else {
					return fmt.Errorf("unknown clause kind: %T", values)
				}
			}
			ruleID, err := uuid.Parse(rule.Id)
			if err != nil {
				return err
			}
			rules[i], err = evaluator.NewRule(ruleID, clauses, rule.Serve)
			if err != nil {
				return err
			}
		}
		flagConfig, err := evaluator.NewFlagConfig(setting.Enabled, setting.Salt, flagID, nil, rules, setting.Fallthrough)
		if err != nil {
			return err
		}
		next[key] = flagConfig
	}
	s.rwmux.Lock()
	s.version = snapshot.Version
	s.environmentName = snapshot.EnvironmentName
	s.flagConfigs = next
	s.rwmux.Unlock()
	return nil
}

// toAnySlice copies a typed slice into a []any for evaluator.NewClause.
func toAnySlice[S ~[]E, E any](s S) []any {
	res := make([]any, len(s))
	for i, v := range s {
		res[i] = v
	}
	return res
}
