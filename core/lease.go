package core

import (
	"context"
	"fmt"
	"sync"
	"time"
)

// Fence is a monotonically increasing token. Every mutating operation must
// present the fence it was issued; a stale fence is rejected so a paused or
// partitioned holder cannot write after its lease was taken over.
type Fence uint64

// LeaseRequest asks for authority over a resource scope.
type LeaseRequest struct {
	Holder   string
	Resource Resource
	Mode     ConstraintMode
	Capacity int
	Scope    string
	TTL      time.Duration
}

// Lease is an active grant. Renew refreshes ExpiresAt; ValidateFence checks
// that the caller still holds current authority for a mutating operation.
type Lease struct {
	ID       string         `json:"id"`
	Holder   string         `json:"holder"`
	Resource Resource       `json:"resource"`
	Mode     ConstraintMode `json:"mode"`
	Scope    string         `json:"scope,omitempty"`
	Fence    Fence          `json:"fence"`
	Expires  time.Time      `json:"expires"`
	Renewed  time.Time      `json:"renewed"`
}

// LeaseManager owns resource serialization. The in-process implementation
// below is correct for a single orchestrator. The interface is the seam for a
// PostgreSQL-backed implementation (advisory locks + fenced rows) when
// multi-process scheduling is needed.
type LeaseManager interface {
	Acquire(ctx context.Context, req LeaseRequest) (Lease, error)
	Renew(ctx context.Context, id string, fence Fence, ttl time.Duration) (Lease, error)
	Release(ctx context.Context, id string, fence Fence) error
	ValidateFence(ctx context.Context, id string, fence Fence) error
	Active(ctx context.Context, resource Resource) ([]Lease, error)
}

// MemLeases is a single-process LeaseManager.
type MemLeases struct {
	mu     sync.Mutex
	next   uint64
	leases map[string]*Lease
	now    func() time.Time
}

func NewMemLeases() *MemLeases {
	return &MemLeases{leases: map[string]*Lease{}, now: time.Now}
}

// SetClock replaces the time source (tests).
func (m *MemLeases) SetClock(fn func() time.Time) { m.now = fn }

func (m *MemLeases) expireLocked(now time.Time) {
	for id, l := range m.leases {
		if !l.Expires.IsZero() && now.After(l.Expires) {
			delete(m.leases, id)
		}
	}
}

// conflictsLocked reports whether an existing lease blocks req.
//
// Compatibility matrix (same resource, overlapping scope):
//   - shared-read + shared-read      → compatible
//   - exclusive/measurement + anything → conflict
//   - capacity + capacity (same N)    → compatible up to N
//   - capacity + shared-read          → conflict
//   - different scopes                → compatible
func (m *MemLeases) conflictsLocked(req LeaseRequest) (*Lease, bool) {
	count := 0
	for _, l := range m.leases {
		if l.Resource.Key() != req.Resource.Key() {
			continue
		}
		if !scopesOverlap(l.Scope, req.Scope) {
			continue
		}
		switch {
		case l.Mode == ConstraintMeasurementIsolated || req.Mode == ConstraintMeasurementIsolated:
			return l, true
		case l.Mode == ConstraintExclusive || req.Mode == ConstraintExclusive:
			return l, true
		case l.Mode == ConstraintSharedRead && req.Mode == ConstraintSharedRead:
			continue
		case l.Mode == ConstraintCapacity && req.Mode == ConstraintCapacity:
			count++
			if count >= req.Capacity {
				return l, true
			}
		default:
			return l, true
		}
	}
	return nil, false
}

// scopesOverlap treats empty scope as the whole resource and otherwise uses
// path-prefix semantics on '/'.
func scopesOverlap(a, b string) bool {
	if a == "" || b == "" {
		return true
	}
	return pathPrefix(a, b) || pathPrefix(b, a)
}

func pathPrefix(prefix, p string) bool {
	if len(p) < len(prefix) {
		return false
	}
	if p[:len(prefix)] != prefix {
		return false
	}
	return len(p) == len(prefix) || p[len(prefix)] == '/'
}

func (m *MemLeases) Acquire(_ context.Context, req LeaseRequest) (Lease, error) {
	if err := req.Resource.Validate(); err != nil {
		return Lease{}, err
	}
	if req.Holder == "" {
		return Lease{}, fmt.Errorf("core: lease holder is required")
	}
	if req.Mode == "" {
		req.Mode = ConstraintExclusive
	}
	if req.Mode == ConstraintCapacity && req.Capacity < 1 {
		req.Capacity = 1
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.now()
	m.expireLocked(now)
	if held, conflict := m.conflictsLocked(req); conflict {
		return Lease{}, fmt.Errorf("%w: held by %s on %s (mode %s)", ErrLeaseConflict, held.Holder, held.Resource, held.Mode)
	}
	m.next++
	l := Lease{
		ID:       fmt.Sprintf("lease_%d", m.next),
		Holder:   req.Holder,
		Resource: req.Resource,
		Mode:     req.Mode,
		Scope:    req.Scope,
		Fence:    Fence(m.next),
		Renewed:  now,
	}
	if req.TTL > 0 {
		l.Expires = now.Add(req.TTL)
	}
	m.leases[l.ID] = &l
	return l, nil
}

func (m *MemLeases) Renew(_ context.Context, id string, fence Fence, ttl time.Duration) (Lease, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.expireLocked(m.now())
	l, ok := m.leases[id]
	if !ok {
		return Lease{}, fmt.Errorf("%w: %s", ErrLeaseExpired, id)
	}
	if l.Fence != fence {
		return Lease{}, ErrStaleFence
	}
	now := m.now()
	l.Renewed = now
	if ttl > 0 {
		l.Expires = now.Add(ttl)
	} else {
		l.Expires = time.Time{}
	}
	return *l, nil
}

func (m *MemLeases) Release(_ context.Context, id string, fence Fence) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	l, ok := m.leases[id]
	if !ok {
		return nil // idempotent
	}
	if l.Fence != fence {
		return ErrStaleFence
	}
	delete(m.leases, id)
	return nil
}

func (m *MemLeases) ValidateFence(_ context.Context, id string, fence Fence) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.expireLocked(m.now())
	l, ok := m.leases[id]
	if !ok {
		return ErrLeaseExpired
	}
	if l.Fence != fence {
		return ErrStaleFence
	}
	return nil
}

func (m *MemLeases) Active(_ context.Context, resource Resource) ([]Lease, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.expireLocked(m.now())
	var out []Lease
	for _, l := range m.leases {
		if resource.Key() == "" || l.Resource.Key() == resource.Key() {
			out = append(out, *l)
		}
	}
	return out, nil
}
