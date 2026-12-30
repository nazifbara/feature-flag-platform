package evaluator

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"uuid"
)

// FlagConfig represents the flag setting
type FlagConfig struct {
	// id identifies the flag and is mixed into the hash, so flags stay
	// independent and renaming one moves nobody
	id uuid.UUID

	archived bool

	// salt is mixed into the hash that buckets users for percentage rollouts
	salt string
	// enabled is the master switch. When true we procces with the
	// allowlist, rules checks
	enabled bool
	// allowlist is a map of unique keys that authorizes getting the feature
	// bypassing the rules
	allowlist map[string]struct{}
	// rules represents the checks deciding the whether or not the current
	// user can get the feature
	rules []Rule
	// fall is the fallthrough result when all the checks fail
	// to answer. It's a rollout percentage of inclusive range [0, 1]
	fall float32
}

// NewFlagConfig ensure the creation of a valid FlagConfig
func NewFlagConfig(enabled bool, flagSalt string, flagID uuid.UUID, allowlist map[string]struct{}, rules []Rule, fall float32) (FlagConfig, error) {
	rulesCopy := slices.Clone(rules)
	allowlistCopy := maps.Clone(allowlist)

	if flagSalt == "" {
		return FlagConfig{}, fmt.Errorf("the flagSalt is required")
	}

	if flagID == uuid.Nil() {
		return FlagConfig{}, fmt.Errorf("the flagID is required")
	}

	if err := checkFallthrough(fall); err != nil {
		return FlagConfig{}, err
	}

	for i, rule := range rulesCopy {
		if rule.id == uuid.Nil() {
			return FlagConfig{}, fmt.Errorf("rule with invalid id at index %d", i)
		}
		if len(rule.clauses) == 0 {
			return FlagConfig{}, fmt.Errorf("rule with no clause at index %d", i)
		}
	}
	for key := range allowlistCopy {
		if key == "" {
			return FlagConfig{}, errors.New("empty key in the allowlist map")
		}
	}

	return FlagConfig{
		id:        flagID,
		salt:      flagSalt,
		enabled:   enabled,
		allowlist: allowlistCopy,
		rules:     rulesCopy,
		fall:      fall,
	}, nil
}

// Copy returns a shallow-independent clone of c with cloned allowlist and
// rules slices.
func (c FlagConfig) Copy() FlagConfig {
	clone := c
	clone.allowlist = maps.Clone(c.allowlist)
	clone.rules = slices.Clone(c.rules)
	return clone
}

// Archive returns a copy of c marked as archived, so Evaluate returns off with
// FlagArchived.
func (c FlagConfig) Archive() FlagConfig {
	configCopy := c.Copy()
	configCopy.archived = true
	return configCopy
}

// Unarchive returns a copy of c with its archived flag cleared.
func (c FlagConfig) Unarchive() FlagConfig {
	configCopy := c.Copy()
	configCopy.archived = false
	return configCopy
}

// WithSetting returns a copy of c with its fallthrough and enabled master
// switch updated.
func (c FlagConfig) WithSetting(fall float32, enabled bool) (FlagConfig, error) {
	configCopy := c.Copy()
	if err := checkFallthrough(fall); err != nil {
		return FlagConfig{}, err
	}
	configCopy.fall = fall
	configCopy.enabled = enabled
	return configCopy, nil
}

// InsertRule returns a copy of c with a new rule inserted at position,
// shifting existing rules at or after position down by one.
func (c FlagConfig) InsertRule(id uuid.UUID, clauses []Clause, serve float32, position int) (FlagConfig, error) {
	configCopy := c.Copy()
	if position < 0 || position > len(c.rules) {
		return FlagConfig{}, fmt.Errorf("rule's position  out of range [0, %d]: %d", len(c.rules), position)
	}
	validatedRule, err := NewRule(id, clauses, serve)
	if err != nil {
		return FlagConfig{}, err
	}
	configCopy.rules = slices.Insert(configCopy.rules, position, validatedRule)
	return configCopy, nil
}

// UpdateRule returns a copy of c with the rule at position replaced by the new
// clauses and serve value.
func (c FlagConfig) UpdateRule(clauses []Clause, serve float32, position int) (FlagConfig, error) {
	configCopy := c.Copy()
	if position < 0 || position > len(c.rules)-1 {
		return FlagConfig{}, fmt.Errorf("rule's position  out of range [0, %d]: %d", len(c.rules)-1, position)
	}
	validatedRule, err := NewRule(c.rules[position].id, clauses, serve)
	if err != nil {
		return FlagConfig{}, err
	}
	configCopy.rules[position] = validatedRule
	return configCopy, nil
}

// MoveRule returns a copy of c with the rule at oldPosition moved to
// newPosition, shifting the intervening rules to keep positions contiguous.
func (c FlagConfig) MoveRule(oldPosition, newPosition int) (FlagConfig, error) {
	configCopy := c.Copy()
	if oldPosition < 0 || oldPosition >= len(c.rules) {
		return FlagConfig{}, fmt.Errorf("old position out of range [0, %d): %d", len(c.rules), oldPosition)
	}
	if newPosition < 0 || newPosition >= len(c.rules) {
		return FlagConfig{}, fmt.Errorf("new position out of range [0, %d): %d", len(c.rules), newPosition)
	}
	r := configCopy.rules[oldPosition]
	configCopy.rules = slices.Delete(configCopy.rules, oldPosition, oldPosition+1)
	configCopy.rules = slices.Insert(configCopy.rules, newPosition, r)
	return configCopy, nil
}

// DeleteRule returns a copy of c without the rule at position, shifting later
// rules up by one.
func (c FlagConfig) DeleteRule(position int) (FlagConfig, error) {
	configCopy := c.Copy()
	if position < 0 || position > len(c.rules)-1 {
		return FlagConfig{}, fmt.Errorf("rule's position  out of range [0, %d]: %d", len(c.rules)-1, position)
	}
	configCopy.rules = slices.Delete(configCopy.rules, position, position+1)
	return configCopy, nil
}

// checkFallthrough checks that fall is in [0, 1] (rejecting NaN as well).
func checkFallthrough(fall float32) error {
	if !(0 <= fall && fall <= 1) {
		return fmt.Errorf("invalid fallthrough value: %f", fall)
	}
	return nil
}
