package core

import (
	"context"
	"slices"
)

// Risk classifies the side effects of a capability. Policy can grant
// read-only work broadly and require approval for mutating/privileged work.
type Risk int

const (
	RiskReadOnly Risk = iota
	RiskMutating
	RiskPrivileged
)

func (r Risk) String() string {
	switch r {
	case RiskReadOnly:
		return "read-only"
	case RiskMutating:
		return "mutating"
	case RiskPrivileged:
		return "privileged"
	default:
		return "unknown"
	}
}

// ConstraintMode is a resource-sharing rule the scheduler must enforce.
type ConstraintMode string

const (
	// ConstraintExclusive: one holder; no other holder of the same scope.
	ConstraintExclusive ConstraintMode = "exclusive"
	// ConstraintSharedRead: many readers, no writer.
	ConstraintSharedRead ConstraintMode = "shared-read"
	// ConstraintCapacity: up to N holders of the same scope.
	ConstraintCapacity ConstraintMode = "capacity"
	// ConstraintMeasurementIsolated: exclusive access for trustworthy
	// benchmarks; conflicts with everything, including other measurements.
	ConstraintMeasurementIsolated ConstraintMode = "measurement-isolated"
	// ConstraintLocalOnly: the capability must run on a particular host.
	ConstraintLocalOnly ConstraintMode = "local-only"
)

// Constraint tells the scheduler how a capability must be serialized.
type Constraint struct {
	Mode ConstraintMode `json:"mode"`
	// N is the holder limit for ConstraintCapacity.
	N int `json:"n,omitempty"`
	// Scope narrows the constraint to a sub-resource, e.g. a path prefix in a
	// repo. Empty means the whole resource.
	Scope string `json:"scope,omitempty"`
}

// Capability is a named set of operations a plugin can perform on a resource.
type Capability struct {
	Name        string       `json:"name"`
	Operations  []string     `json:"operations"`
	Risk        Risk         `json:"risk"`
	Constraints []Constraint `json:"constraints,omitempty"`
}

// Allows reports whether op is one of the capability's operations.
func (c Capability) Allows(op string) bool { return slices.Contains(c.Operations, op) }

// CapabilityProvider answers "what can be done to this resource?".
type CapabilityProvider interface {
	Capabilities(ctx context.Context, r Resource) ([]Capability, error)
}
