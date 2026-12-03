package protocol

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"unicode/utf8"

	"grad/protocol/registry"
)

const (
	OperatorMax = "max"
	OperatorMin = "min"
	OperatorIn  = "in"
	OperatorEq  = "eq"
)

// Constraint is a predicate over one named value. Value is strict JSON interpreted by Operator.
type Constraint struct {
	Operator string          `json:"op"`
	Value    json.RawMessage `json:"value"`
}

// Constraints are conjunctive. A child may introduce a new predicate but may
// neither remove nor weaken any predicate inherited from its parent.
type Constraints map[string]Constraint

// Operator defines a deterministic predicate and its attenuation relation. The
// three functions must be safe for concurrent calls. They receive caller-owned,
// canonical JSON bytes that the operator may read during the call. Attenuates
// must return true only when every value allowed by child is allowed by parent.
type Operator struct {
	Validate   func(bound json.RawMessage) error
	Attenuates func(parent, child json.RawMessage) bool
	Allows     func(bound, value json.RawMessage) bool
}

// OperatorRegistry makes additional predicates available to signing and verification.
// The zero value and a nil registry support the built-ins. Registration is
// concurrency-safe and existing definitions cannot be replaced.
type OperatorRegistry struct {
	mu     sync.RWMutex
	custom map[string]Operator
}

// Register adds an operator. It rejects duplicate names, built-in replacements,
// and incomplete definitions.
func (r *OperatorRegistry) Register(name string, operator Operator) error {
	if r == nil || !validConstraintKey(name) || operator.Validate == nil || operator.Attenuates == nil || operator.Allows == nil {
		return registry.NewError(ErrCodeInvalidSchema, "invalid constraint operator definition")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, exists := builtinOperators[name]; exists {
		return registry.NewError(ErrCodeInvalidSchema, fmt.Sprintf("constraint operator %q is built in", name))
	}
	if _, exists := r.custom[name]; exists {
		return registry.NewError(ErrCodeInvalidSchema, fmt.Sprintf("constraint operator %q is already registered", name))
	}
	if r.custom == nil {
		r.custom = make(map[string]Operator)
	}
	r.custom[name] = operator
	return nil
}

// Validate checks every constraint and rejects unregistered operators.
func (r *OperatorRegistry) Validate(constraints Constraints) error {
	for _, key := range sortedConstraintKeys(constraints) {
		if _, err := r.parse(key, constraints[key]); err != nil {
			return err
		}
	}
	return nil
}

// VerifyAttenuation checks that child narrows parent. A missing key, changed
// operator, or relaxed bound is a DELEGATION_EXPANSION.
func (r *OperatorRegistry) VerifyAttenuation(parent, child Constraints) error {
	for _, key := range slices.Sorted(maps.Keys(parent)) {
		parentConstraint := parent[key]
		childConstraint, exists := child[key]
		if !exists || childConstraint.Operator != parentConstraint.Operator {
			return delegationExpansion(key)
		}
		parsedParent, err := r.parse(key, parentConstraint)
		if err != nil {
			return err
		}
		parsedChild, err := r.parse(key, childConstraint)
		if err != nil {
			return err
		}
		if !parsedParent.operator.Attenuates(parsedParent.bound, parsedChild.bound) {
			return delegationExpansion(key)
		}
	}
	for _, key := range slices.Sorted(maps.Keys(child)) {
		if _, inherited := parent[key]; !inherited {
			if _, err := r.parse(key, child[key]); err != nil {
				return err
			}
		}
	}
	return nil
}

// VerifyValues checks the requested predicates against values supplied by a
// trusted caller. A missing value or an unsatisfied predicate fails closed.
func (r *OperatorRegistry) VerifyValues(constraints Constraints, values map[string]json.RawMessage) error {
	for _, key := range sortedConstraintKeys(constraints) {
		parsed, err := r.parse(key, constraints[key])
		if err != nil {
			return err
		}
		value, err := CanonicalizeJSON(values[key])
		if err != nil || !parsed.operator.Allows(parsed.bound, value) {
			return registry.NewError(ErrCodeBindingMismatch, fmt.Sprintf("value does not satisfy constraint %q", key))
		}
	}
	return nil
}

// VerifyAttenuation checks parent and child with the standard operators.
func VerifyAttenuation(parent, child Constraints) error {
	return (*OperatorRegistry)(nil).VerifyAttenuation(parent, child)
}

type parsedConstraint struct {
	operator Operator
	bound    json.RawMessage
}

func (r *OperatorRegistry) parse(key string, constraint Constraint) (parsedConstraint, error) {
	bound, err := canonicalConstraint(key, constraint)
	if err != nil {
		return parsedConstraint{}, err
	}
	operator, ok := builtinOperators[constraint.Operator]
	if !ok && r != nil {
		r.mu.RLock()
		operator, ok = r.custom[constraint.Operator]
		r.mu.RUnlock()
	}
	if !ok {
		return parsedConstraint{}, registry.NewError(ErrCodeInvalidSchema, fmt.Sprintf("constraint %q uses an unregistered operator", key))
	}
	if err := operator.Validate(bound); err != nil {
		return parsedConstraint{}, registry.WrapError(ErrCodeInvalidSchema, fmt.Sprintf("invalid constraint %q", key), err)
	}
	return parsedConstraint{operator, bound}, nil
}

func cloneConstraints(constraints Constraints) Constraints {
	cloned := make(Constraints, len(constraints))
	for key, constraint := range constraints {
		constraint.Value = bytes.Clone(constraint.Value)
		cloned[key] = constraint
	}
	return cloned
}

func sortedConstraintKeys(constraints Constraints) []string {
	return slices.Sorted(maps.Keys(constraints))
}

func canonicalConstraint(key string, constraint Constraint) (json.RawMessage, error) {
	if !validConstraintKey(key) || !validConstraintKey(constraint.Operator) {
		return nil, registry.NewError(ErrCodeInvalidSchema, "invalid constraint key or operator name")
	}
	bound, err := CanonicalizeJSON(constraint.Value)
	if err != nil || bytes.Equal(bound, []byte("null")) {
		return nil, registry.NewError(ErrCodeInvalidSchema, fmt.Sprintf("constraint %q requires a strict non-null JSON value", key))
	}
	return bound, nil
}

func validConstraintKey(key string) bool {
	return key != "" && utf8.ValidString(key) && strings.TrimSpace(key) == key && !strings.ContainsRune(key, '*')
}

func delegationExpansion(key string) error {
	return registry.NewErrorWithAliases(ErrCodeDelegationExpansion, fmt.Sprintf("child widens constraint %q", key), ErrCodeGrantChainInvalid)
}

var builtinOperators = map[string]Operator{
	OperatorMax: integerOperator(func(bound, value int64) bool { return value <= bound }),
	OperatorMin: integerOperator(func(bound, value int64) bool { return value >= bound }),
	OperatorIn: {
		Validate: func(bound json.RawMessage) error {
			var items []string
			if err := DecodeStrictJSON(bound, &items); err != nil {
				return err
			}
			return registry.ValidateStringSet(items, 0, false)
		},
		Attenuates: func(parent, child json.RawMessage) bool {
			var parentItems, childItems []string
			_ = json.Unmarshal(parent, &parentItems)
			_ = json.Unmarshal(child, &childItems)
			allowed := make(map[string]struct{}, len(parentItems))
			for _, item := range parentItems {
				allowed[item] = struct{}{}
			}
			for _, item := range childItems {
				if _, ok := allowed[item]; !ok {
					return false
				}
			}
			return true
		},
		Allows: func(bound, value json.RawMessage) bool {
			var items []string
			var item string
			_ = json.Unmarshal(bound, &items)
			return DecodeStrictJSON(value, &item) == nil && slices.Contains(items, item)
		},
	},
	OperatorEq: {
		Validate:   func(json.RawMessage) error { return nil },
		Attenuates: equalJSON,
		Allows:     equalJSON,
	},
}

func integerOperator(allows func(bound, value int64) bool) Operator {
	compare := func(bound, value json.RawMessage) bool {
		var limit, candidate int64
		_ = json.Unmarshal(bound, &limit)
		return DecodeStrictJSON(value, &candidate) == nil && allows(limit, candidate)
	}
	return Operator{
		Validate: func(bound json.RawMessage) error {
			var integer int64
			return DecodeStrictJSON(bound, &integer)
		},
		Attenuates: compare,
		Allows:     compare,
	}
}

func equalJSON(left, right json.RawMessage) bool { return bytes.Equal(left, right) }
