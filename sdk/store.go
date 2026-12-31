package sdk

import (
	"fmt"
	"maps"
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

type flagConfigs = map[string]evaluator.FlagConfig

// store holds the SDK's local flag configurations, environment name, and
// synced version in memory for concurrent evaluation.
type store struct {
	readyCh         chan struct{}
	ready           bool
	environmentName string
	version         int64
	flagConfigs     flagConfigs
	rwmux           sync.RWMutex
}

// newStore returns an empty store ready for concurrent use.
func newStore() *store {
	return &store{
		readyCh:     make(chan struct{}),
		flagConfigs: make(flagConfigs),
		rwmux:       sync.RWMutex{},
	}
}

// currentVersion returns the last applied environment version under the read
// lock, or 0 before the first sync.
func (s *store) currentVersion() (version int64) {
	s.rwmux.RLock()
	version = s.version
	s.rwmux.RUnlock()
	return version
}

// get looks up flagKey under the read lock, returning ErrNotReady before the
// store has synced or ErrFlagNotFound if the key is absent.
func (s *store) get(flagKey string) (evaluator.FlagConfig, error) {
	s.rwmux.RLock()
	defer s.rwmux.RUnlock()
	if !s.ready {
		return evaluator.FlagConfig{}, ErrNotReady
	}
	config, ok := s.flagConfigs[flagKey]
	if !ok {
		return evaluator.FlagConfig{}, ErrFlagNotFound
	}
	return config, nil
}

// applySnapshot atomically replaces the store's version, environment name, and
// local flag configurations with those in snapshot. If parsing fails, the
// existing state is left untouched.
func (s *store) applySnapshot(snapshot *sdkv1.Snapshot) error {
	if snapshot == nil {
		return nil
	}
	next := make(flagConfigs, len(snapshot.Data))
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
			clauses, err := clausesFromProto(rule.Clauses)
			if err != nil {
				return err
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
		if setting.Archived {
			flagConfig = flagConfig.Archive()
		}
		next[key] = flagConfig
	}
	s.rwmux.Lock()
	s.version = snapshot.Version
	s.environmentName = snapshot.EnvironmentName
	s.flagConfigs = next
	if !s.ready {
		s.ready = true
		close(s.readyCh)
	}
	s.rwmux.Unlock()
	return nil
}

// applyChangeLogs applies changeLogs in order on top of the store's current
// version, all or nothing: each entry must target the version right after the
// previous one, and if any entry fails to parse or apply, the store is left as
// it was.
func (s *store) applyChangeLogs(changeLogs *sdkv1.ChangeLogs) error {
	if changeLogs == nil || len(changeLogs.Items) == 0 {
		return nil
	}
	changes := make([]change, len(changeLogs.Items))
	for i, log := range changeLogs.Items {
		c, err := logToChange(log)
		if err != nil {
			return err
		}
		changes[i] = c
	}
	next := maps.Clone(s.flagConfigs)
	var err error
	version := s.version
	for i, change := range changes {
		targetVersion := changeLogs.Items[i].TargetVersion
		if targetVersion != version+1 {
			return fmt.Errorf("can't apply change from %d to %d", version, targetVersion)
		}
		next, err = change.apply(next)
		if err != nil {
			return err
		}
		version = targetVersion
	}
	s.rwmux.Lock()
	s.flagConfigs = next
	s.version = version
	if !s.ready {
		s.ready = true
		close(s.readyCh)
	}
	s.rwmux.Unlock()
	return nil
}

// logToChange parses and validates log into a change, off the store's lock, so
// applying it only touches the flag map.
func logToChange(log *sdkv1.ChangeLog) (change, error) {
	switch a := log.GetAction().(type) {
	case *sdkv1.ChangeLog_EnvironmentDeleted:
		return &environmentDeletedChange{}, nil
	case *sdkv1.ChangeLog_FlagCreated:
		id, err := uuid.Parse(a.FlagCreated.Id)
		if err != nil {
			return nil, err
		}
		cfg, err := evaluator.NewFlagConfig(a.FlagCreated.Enabled, a.FlagCreated.Salt, id, nil, nil,
			a.FlagCreated.Fallthrough)
		if err != nil {
			return nil, err
		}
		return &flagCreatedChange{key: a.FlagCreated.Key, config: cfg}, nil
	case *sdkv1.ChangeLog_FlagUpdated:
		return &flagUpdatedChange{oldKey: a.FlagUpdated.OldKey, newKey: a.FlagUpdated.NewKey}, nil
	case *sdkv1.ChangeLog_FlagArchived:
		return &flagArchivedChange{key: a.FlagArchived.Key}, nil
	case *sdkv1.ChangeLog_FlagUnarchived:
		return &flagUnarchivedChange{key: a.FlagUnarchived.Key}, nil

	case *sdkv1.ChangeLog_FlagDeleted:
		return &flagDeletedChange{
			key: a.FlagDeleted.Key,
		}, nil
	case *sdkv1.ChangeLog_SettingUpdated:
		return &flagSettingUpdatedChange{
			key:     a.SettingUpdated.FlagKey,
			enabled: a.SettingUpdated.Enabled,
			fall:    a.SettingUpdated.Fallthrough,
		}, nil
	case *sdkv1.ChangeLog_RuleCreated:
		ruleID, err := uuid.Parse(a.RuleCreated.Id)
		if err != nil {
			return nil, err
		}
		clauses, err := clausesFromProto(a.RuleCreated.Clauses)
		if err != nil {
			return nil, err
		}
		return &ruleCreatedChange{
			id:       ruleID,
			key:      a.RuleCreated.FlagKey,
			serve:    a.RuleCreated.Serve,
			position: a.RuleCreated.NewPosition,
			clauses:  clauses,
		}, nil
	case *sdkv1.ChangeLog_RuleUpdated:
		clauses, err := clausesFromProto(a.RuleUpdated.Clauses)
		if err != nil {
			return nil, err
		}
		return &ruleUpdatedChange{
			key:      a.RuleUpdated.FlagKey,
			position: a.RuleUpdated.NewPosition,
			clauses:  clauses,
			serve:    a.RuleUpdated.Serve,
		}, nil
	case *sdkv1.ChangeLog_RulePositionChanged:
		return &rulePositionChange{
			key:         a.RulePositionChanged.FlagKey,
			oldPosition: a.RulePositionChanged.OldPosition,
			newPosition: a.RulePositionChanged.NewPosition,
		}, nil
	case *sdkv1.ChangeLog_RuleDeleted:
		return &ruleDeletedChange{
			key:      a.RuleDeleted.FlagKey,
			position: a.RuleDeleted.NewPosition,
		}, nil
	default:
		return nil, fmt.Errorf("unknown action %T", a)
	}
}

// change is one parsed change log entry, applied to a copy of the store's
// flag configurations.
type change interface {
	apply(flagConfigs) (flagConfigs, error)
}

type environmentDeletedChange struct{}

func (c environmentDeletedChange) apply(configs flagConfigs) (flagConfigs, error) {
	return nil, ErrEnvironmentDeleted
}

type flagCreatedChange struct {
	key    string
	config evaluator.FlagConfig
}

func (c flagCreatedChange) apply(configs flagConfigs) (flagConfigs, error) {
	if _, err := getConfig(c.key, configs); err == nil {
		return nil, fmt.Errorf("flag key already exist: %s", c.key)
	}
	configs[c.key] = c.config
	return configs, nil
}

type flagUpdatedChange struct {
	oldKey string
	newKey string
}

func (c flagUpdatedChange) apply(configs flagConfigs) (flagConfigs, error) {
	config, ok := configs[c.oldKey]
	if !ok {
		return flagConfigs{}, fmt.Errorf("no config found for flag key: %s", c.oldKey)
	}
	delete(configs, c.oldKey)
	configs[c.newKey] = config
	return configs, nil
}

type flagDeletedChange struct {
	key string
}

func (c flagDeletedChange) apply(configs flagConfigs) (flagConfigs, error) {
	if _, ok := configs[c.key]; !ok {
		return flagConfigs{}, fmt.Errorf("no config found for flag key: %s", c.key)
	}
	delete(configs, c.key)
	return configs, nil
}

type flagArchivedChange struct {
	key string
}

func (c flagArchivedChange) apply(configs flagConfigs) (flagConfigs, error) {
	if _, ok := configs[c.key]; !ok {
		return nil, fmt.Errorf("no config found for flag key: %s", c.key)
	}
	configs[c.key] = configs[c.key].Archive()
	return configs, nil
}

type flagUnarchivedChange struct {
	key string
}

func (c flagUnarchivedChange) apply(configs flagConfigs) (flagConfigs, error) {
	if _, ok := configs[c.key]; !ok {
		return nil, fmt.Errorf("no config found for flag key: %s", c.key)
	}
	configs[c.key] = configs[c.key].Unarchive()
	return configs, nil
}

type flagSettingUpdatedChange struct {
	key     string
	enabled bool
	fall    float32
}

func (c flagSettingUpdatedChange) apply(configs flagConfigs) (flagConfigs, error) {
	if _, ok := configs[c.key]; !ok {
		return flagConfigs{}, fmt.Errorf("no config found for flag key: %s", c.key)
	}
	config, err := configs[c.key].WithSetting(c.fall, c.enabled)
	if err != nil {
		return nil, err
	}
	configs[c.key] = config
	return configs, nil
}

type ruleCreatedChange struct {
	id       uuid.UUID
	key      string
	serve    float32
	position int32
	clauses  []evaluator.Clause
}

func (c ruleCreatedChange) apply(configs flagConfigs) (flagConfigs, error) {
	config, err := getConfig(c.key, configs)
	if err != nil {
		return nil, err
	}
	configs[c.key], err = config.InsertRule(c.id, c.clauses, c.serve, int(c.position))
	if err != nil {
		return nil, err
	}
	return configs, nil
}

type ruleUpdatedChange struct {
	key      string
	serve    float32
	position int32
	clauses  []evaluator.Clause
}

func (c ruleUpdatedChange) apply(configs flagConfigs) (flagConfigs, error) {
	config, err := getConfig(c.key, configs)
	if err != nil {
		return nil, err
	}
	configs[c.key], err = config.UpdateRule(c.clauses, c.serve, int(c.position))
	if err != nil {
		return nil, err
	}
	return configs, nil
}

type ruleDeletedChange struct {
	key      string
	position int32
}

func (c ruleDeletedChange) apply(configs flagConfigs) (flagConfigs, error) {
	config, err := getConfig(c.key, configs)
	if err != nil {
		return nil, err
	}
	configs[c.key], err = config.DeleteRule(int(c.position))
	if err != nil {
		return nil, err
	}
	return configs, nil
}

type rulePositionChange struct {
	key         string
	oldPosition int32
	newPosition int32
}

func (c rulePositionChange) apply(configs flagConfigs) (flagConfigs, error) {
	config, err := getConfig(c.key, configs)
	if err != nil {
		return nil, err
	}
	configs[c.key], err = config.MoveRule(int(c.oldPosition), int(c.newPosition))
	if err != nil {
		return nil, err
	}
	return configs, nil
}

// clausesFromProto turns the API's clauses into evaluator clauses, each kind
// taken from whichever values are set.
func clausesFromProto(protoClauses []*flagsettingv1.Clause) ([]evaluator.Clause, error) {
	clauses := make([]evaluator.Clause, len(protoClauses))
	var err error
	for i, c := range protoClauses {
		values := c.GetValues()
		switch v := values.(type) {
		case *flagsettingv1.Clause_StringValues:
			clauses[i], err = evaluator.NewClause(c.Attribute, protoOperators[c.Operator], evaluator.StringClause, toAnySlice(v.StringValues.GetValues()))
			if err != nil {
				return nil, err
			}
		case *flagsettingv1.Clause_BoolValues:
			clauses[i], err = evaluator.NewClause(c.Attribute, protoOperators[c.Operator], evaluator.BooleanClause, toAnySlice(v.BoolValues.GetValues()))
			if err != nil {
				return nil, err
			}
		case *flagsettingv1.Clause_NumberValues:
			clauses[i], err = evaluator.NewClause(c.Attribute, protoOperators[c.Operator], evaluator.NumberClause, toAnySlice(v.NumberValues.GetValues()))
			if err != nil {
				return nil, err
			}
		default:
			return nil, fmt.Errorf("unknown clause kind: %T", values)
		}
	}
	return clauses, nil
}

// getConfig gives the flag configuration under key, or an error if there's
// none.
func getConfig(key string, configs flagConfigs) (evaluator.FlagConfig, error) {
	if v, ok := configs[key]; ok {
		return v, nil
	}
	return evaluator.FlagConfig{}, fmt.Errorf("no config found for flag key: %s", key)
}

// toAnySlice copies a typed slice into a []any for evaluator.NewClause.
func toAnySlice[S ~[]E, E any](s S) []any {
	res := make([]any, len(s))
	for i, v := range s {
		res[i] = v
	}
	return res
}
