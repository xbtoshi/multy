package core

import (
	"context"
	"fmt"
	"time"
)

// OpenRequest asks the orchestrator to open an authorized session.
type OpenRequest struct {
	Agent      string
	Resource   Resource
	Capability string
	// Mode is the lease mode for the session. Empty defaults to
	// ConstraintExclusive.
	Mode     ConstraintMode
	Scope    string
	Capacity int
	// TTL bounds the lease. Zero means no expiry (the caller must close).
	TTL time.Duration
}

// Router is the orchestrator entry point: policy → lease → plugin session.
//
// The order matters. Policy first (cheap, no state). Lease second (reserves
// the resource). Session last (may spawn processes/connections). If the
// plugin fails to open, the lease is released.
type Router struct {
	Registry *Registry
	Policy   Policy
	Leases   LeaseManager
}

func NewRouter(reg *Registry, pol Policy, leases LeaseManager) *Router {
	return &Router{Registry: reg, Policy: pol, Leases: leases}
}

// Open authorizes, leases and opens a Session.
func (rt *Router) Open(ctx context.Context, req OpenRequest) (Session, Lease, error) {
	if err := req.Resource.Validate(); err != nil {
		return nil, Lease{}, err
	}
	plugin, cap, err := rt.Registry.Resolve(ctx, req.Resource, req.Capability)
	if err != nil {
		return nil, Lease{}, err
	}
	decision, reason, err := rt.Policy.Check(ctx, Request{
		Agent:      req.Agent,
		Resource:   req.Resource,
		Capability: cap.Name,
		Risk:       cap.Risk,
		Scope:      req.Scope,
	})
	if err != nil {
		return nil, Lease{}, err
	}
	switch decision {
	case DecisionDeny:
		return nil, Lease{}, fmt.Errorf("%w: %s", ErrDenied, reason)
	case DecisionAsk:
		return nil, Lease{}, fmt.Errorf("%w: %s", ErrApprovalRequired, reason)
	}
	mode := req.Mode
	if mode == "" {
		mode = ConstraintExclusive
	}
	lease, err := rt.Leases.Acquire(ctx, LeaseRequest{
		Holder:   req.Agent,
		Resource: req.Resource,
		Mode:     mode,
		Capacity: req.Capacity,
		Scope:    req.Scope,
		TTL:      req.TTL,
	})
	if err != nil {
		return nil, Lease{}, err
	}
	sess, err := plugin.OpenSession(ctx, req.Resource, Grant{
		LeaseID:      lease.ID,
		Fence:        uint64(lease.Fence),
		Capabilities: []string{cap.Name},
		Scope:        req.Scope,
		ExpiresAt:    lease.Expires,
	})
	if err != nil {
		_ = rt.Leases.Release(ctx, lease.ID, lease.Fence)
		return nil, Lease{}, err
	}
	return &fencedSession{Session: sess, leases: rt.Leases, lease: lease}, lease, nil
}

// fencedSession wraps a plugin session and checks the fence on every
// mutating invocation. The core owns the lease; the plugin never sees it.
type fencedSession struct {
	Session
	leases LeaseManager
	lease  Lease
}

func (s *fencedSession) Invoke(ctx context.Context, in Invocation) (Result, error) {
	if err := s.leases.ValidateFence(ctx, s.lease.ID, s.lease.Fence); err != nil {
		return Result{}, err
	}
	return s.Session.Invoke(ctx, in)
}

func (s *fencedSession) Close(ctx context.Context) error {
	err := s.Session.Close(ctx)
	_ = s.leases.Release(ctx, s.lease.ID, s.lease.Fence)
	return err
}
