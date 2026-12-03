package core

import (
	"context"
	"fmt"
)

// Request is the policy question asked before a session is opened or an
// operation is invoked.
type Request struct {
	Agent      string
	Resource   Resource
	Capability string
	Operation  string
	Risk       Risk
	Scope      string
}

// Decision is the policy answer.
type Decision int

const (
	DecisionAllow Decision = iota
	DecisionDeny
	DecisionAsk
)

func (d Decision) String() string {
	switch d {
	case DecisionAllow:
		return "allow"
	case DecisionDeny:
		return "deny"
	case DecisionAsk:
		return "ask"
	default:
		return "unknown"
	}
}

// Policy is the core-owned authority boundary. It must be consulted for every
// privileged operation; plugins never decide authorization for themselves.
type Policy interface {
	Check(ctx context.Context, req Request) (Decision, string, error)
}

// PolicyFunc adapts a function to Policy.
type PolicyFunc func(ctx context.Context, req Request) (Decision, string, error)

func (f PolicyFunc) Check(ctx context.Context, req Request) (Decision, string, error) {
	return f(ctx, req)
}

// ReadOnlyPolicy allows read-only work and denies everything else. It is the
// safe default for a first deployment.
type ReadOnlyPolicy struct{}

func (ReadOnlyPolicy) Check(_ context.Context, req Request) (Decision, string, error) {
	if req.Risk <= RiskReadOnly {
		return DecisionAllow, "read-only policy", nil
	}
	return DecisionDeny, fmt.Sprintf("read-only policy denies %s operation %s", req.Risk, req.Operation), nil
}

// AskOnMutation allows reads, asks for mutating work, and denies privileged
// work. Useful when an operator is available to approve writes.
type AskOnMutation struct{}

func (AskOnMutation) Check(_ context.Context, req Request) (Decision, string, error) {
	switch req.Risk {
	case RiskReadOnly:
		return DecisionAllow, "read-only work", nil
	case RiskMutating:
		return DecisionAsk, "mutating work needs operator approval", nil
	default:
		return DecisionDeny, "privileged work is denied by default", nil
	}
}

// AllowAll is an explicit, auditable choice for trusted local runs.
type AllowAll struct{}

func (AllowAll) Check(context.Context, Request) (Decision, string, error) {
	return DecisionAllow, "allow-all policy", nil
}
