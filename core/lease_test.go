package core

import (
	"context"
	"errors"
	"testing"
	"time"
)

func testResource(id string) Resource { return Resource{Kind: "git-repo", ID: id} }

func TestMemLeasesExclusiveConflict(t *testing.T) {
	m := NewMemLeases()
	ctx := context.Background()
	r := testResource("/repo")

	l1, err := m.Acquire(ctx, LeaseRequest{Holder: "w1", Resource: r, Mode: ConstraintExclusive})
	if err != nil {
		t.Fatal(err)
	}
	_, err = m.Acquire(ctx, LeaseRequest{Holder: "w2", Resource: r, Mode: ConstraintExclusive})
	if !errors.Is(err, ErrLeaseConflict) {
		t.Fatalf("expected ErrLeaseConflict, got %v", err)
	}
	if err := m.Release(ctx, l1.ID, l1.Fence); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Acquire(ctx, LeaseRequest{Holder: "w2", Resource: r}); err != nil {
		t.Fatalf("acquire after release: %v", err)
	}
}

func TestMemLeasesSharedRead(t *testing.T) {
	m := NewMemLeases()
	ctx := context.Background()
	r := testResource("/repo")

	if _, err := m.Acquire(ctx, LeaseRequest{Holder: "r1", Resource: r, Mode: ConstraintSharedRead}); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Acquire(ctx, LeaseRequest{Holder: "r2", Resource: r, Mode: ConstraintSharedRead}); err != nil {
		t.Fatalf("two readers should coexist: %v", err)
	}
	if _, err := m.Acquire(ctx, LeaseRequest{Holder: "w1", Resource: r, Mode: ConstraintExclusive}); !errors.Is(err, ErrLeaseConflict) {
		t.Fatalf("writer must conflict with readers, got %v", err)
	}
}

func TestMemLeasesScopeOverlap(t *testing.T) {
	m := NewMemLeases()
	ctx := context.Background()
	r := testResource("/repo")

	if _, err := m.Acquire(ctx, LeaseRequest{Holder: "w1", Resource: r, Scope: "pkg/auth"}); err != nil {
		t.Fatal(err)
	}
	// sibling directory does not conflict
	if _, err := m.Acquire(ctx, LeaseRequest{Holder: "w2", Resource: r, Scope: "pkg/web"}); err != nil {
		t.Fatalf("sibling scope should not conflict: %v", err)
	}
	// nested path conflicts
	_, err := m.Acquire(ctx, LeaseRequest{Holder: "w3", Resource: r, Scope: "pkg/auth/login"})
	if !errors.Is(err, ErrLeaseConflict) {
		t.Fatalf("nested scope should conflict, got %v", err)
	}
	// parent of held scope conflicts
	_, err = m.Acquire(ctx, LeaseRequest{Holder: "w4", Resource: r, Scope: "pkg"})
	if !errors.Is(err, ErrLeaseConflict) {
		t.Fatalf("parent scope should conflict, got %v", err)
	}
}

func TestMemLeasesFenceAndExpiry(t *testing.T) {
	m := NewMemLeases()
	now := time.Unix(1_700_000_000, 0)
	m.SetClock(func() time.Time { return now })
	ctx := context.Background()
	r := testResource("/repo")

	l, err := m.Acquire(ctx, LeaseRequest{Holder: "w1", Resource: r, TTL: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	if err := m.ValidateFence(ctx, l.ID, l.Fence); err != nil {
		t.Fatalf("fresh fence should validate: %v", err)
	}
	if err := m.ValidateFence(ctx, l.ID, l.Fence+1); !errors.Is(err, ErrStaleFence) {
		t.Fatalf("expected ErrStaleFence, got %v", err)
	}
	now = now.Add(2 * time.Minute)
	if err := m.ValidateFence(ctx, l.ID, l.Fence); !errors.Is(err, ErrLeaseExpired) {
		t.Fatalf("expected ErrLeaseExpired, got %v", err)
	}
	// expired lease frees the resource
	if _, err := m.Acquire(ctx, LeaseRequest{Holder: "w2", Resource: r}); err != nil {
		t.Fatalf("expired lease should release resource: %v", err)
	}
}

func TestMemLeasesCapacity(t *testing.T) {
	m := NewMemLeases()
	ctx := context.Background()
	r := testResource("/repo")

	for i := 0; i < 2; i++ {
		if _, err := m.Acquire(ctx, LeaseRequest{Holder: "w", Resource: r, Mode: ConstraintCapacity, Capacity: 2}); err != nil {
			t.Fatalf("capacity slot %d: %v", i, err)
		}
	}
	_, err := m.Acquire(ctx, LeaseRequest{Holder: "w3", Resource: r, Mode: ConstraintCapacity, Capacity: 2})
	if !errors.Is(err, ErrLeaseConflict) {
		t.Fatalf("third holder should exceed capacity, got %v", err)
	}
}

func TestMemLeasesRenew(t *testing.T) {
	m := NewMemLeases()
	ctx := context.Background()
	r := testResource("/repo")
	l, _ := m.Acquire(ctx, LeaseRequest{Holder: "w1", Resource: r, TTL: time.Minute})

	before := l.Expires
	time.Sleep(time.Millisecond)
	got, err := m.Renew(ctx, l.ID, l.Fence, 5*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Expires.After(before) {
		t.Fatalf("renew did not extend expiry: %v -> %v", before, got.Expires)
	}
	if _, err := m.Renew(ctx, l.ID, l.Fence+9, time.Minute); !errors.Is(err, ErrStaleFence) {
		t.Fatalf("stale renew should fail, got %v", err)
	}
}
