package core

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
)

// dummyPlugin proves the seam: a non-repo resource shape with zero changes to
// the router, lease manager, policy, or session machinery.
type dummyPlugin struct {
	name  string
	kind  string
	caps  []Capability
	opens int
}

func (p *dummyPlugin) Name() string    { return p.name }
func (p *dummyPlugin) Kinds() []string { return []string{p.kind} }
func (p *dummyPlugin) Capabilities(context.Context, Resource) ([]Capability, error) {
	return p.caps, nil
}
func (p *dummyPlugin) OpenSession(_ context.Context, r Resource, g Grant) (Session, error) {
	p.opens++
	return &dummySession{id: p.name + "/" + g.LeaseID, resource: r, grant: g}, nil
}

type dummySession struct {
	id       string
	resource Resource
	grant    Grant
	closed   bool
}

func (s *dummySession) ID() string                                    { return s.id }
func (s *dummySession) Resource() Resource                            { return s.resource }
func (s *dummySession) Observe(context.Context) (Observation, error)  { return Observation{}, nil }
func (s *dummySession) Artifacts(context.Context) ([]Artifact, error) { return nil, nil }
func (s *dummySession) Close(context.Context) error                   { s.closed = true; return nil }
func (s *dummySession) Invoke(_ context.Context, in Invocation) (Result, error) {
	return Result{Output: json.RawMessage(`{"op":"` + in.Operation + `"}`)}, nil
}

func TestIntegrationTwoTargetKindsOneRouter(t *testing.T) {
	reg := NewRegistry()
	phone := &dummyPlugin{
		name: "mock-phone",
		kind: "mock-phone",
		caps: []Capability{
			{Name: "device.observe", Operations: []string{"screenshot"}, Risk: RiskReadOnly},
			{Name: "device.ui", Operations: []string{"tap"}, Risk: RiskMutating, Constraints: []Constraint{{Mode: ConstraintExclusive}}},
		},
	}
	repo := &dummyPlugin{
		name: "git-workspace",
		kind: "git-repo",
		caps: []Capability{
			{Name: "fs.write", Operations: []string{"write"}, Risk: RiskMutating},
		},
	}
	if err := reg.Register(phone); err != nil {
		t.Fatal(err)
	}
	if err := reg.Register(repo); err != nil {
		t.Fatal(err)
	}
	rt := NewRouter(reg, AllowAll{}, NewMemLeases())
	ctx := context.Background()

	// open a phone session and a repo session concurrently — different kinds
	// must not interfere
	phoneSess, _, err := rt.Open(ctx, OpenRequest{Agent: "w1", Resource: Resource{Kind: "mock-phone", ID: "p1"}, Capability: "device.ui"})
	if err != nil {
		t.Fatal(err)
	}
	repoSess, _, err := rt.Open(ctx, OpenRequest{Agent: "w2", Resource: Resource{Kind: "git-repo", ID: "/repo"}, Capability: "fs.write"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := phoneSess.Invoke(ctx, Invocation{Capability: "device.ui", Operation: "tap"}); err != nil {
		t.Fatal(err)
	}
	if _, err := repoSess.Invoke(ctx, Invocation{Capability: "fs.write", Operation: "write"}); err != nil {
		t.Fatal(err)
	}
	if err := phoneSess.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if err := repoSess.Close(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestIntegrationSecondMutatingPhoneSessionConflicts(t *testing.T) {
	reg := NewRegistry()
	phone := &dummyPlugin{
		name: "mock-phone",
		kind: "mock-phone",
		caps: []Capability{
			{Name: "device.ui", Operations: []string{"tap"}, Risk: RiskMutating},
		},
	}
	_ = reg.Register(phone)
	rt := NewRouter(reg, AllowAll{}, NewMemLeases())
	ctx := context.Background()

	s1, lease, err := rt.Open(ctx, OpenRequest{Agent: "w1", Resource: Resource{Kind: "mock-phone", ID: "p1"}, Capability: "device.ui"})
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = rt.Open(ctx, OpenRequest{Agent: "w2", Resource: Resource{Kind: "mock-phone", ID: "p1"}, Capability: "device.ui"})
	if !errors.Is(err, ErrLeaseConflict) {
		t.Fatalf("second mutating phone session should conflict, got %v", err)
	}
	// after the first closes, the second can open
	_ = s1.Close(ctx)
	_ = lease
	if _, _, err := rt.Open(ctx, OpenRequest{Agent: "w2", Resource: Resource{Kind: "mock-phone", ID: "p1"}, Capability: "device.ui"}); err != nil {
		t.Fatalf("open after close: %v", err)
	}
}

func TestIntegrationApprovalGateLeavesNoLease(t *testing.T) {
	reg := NewRegistry()
	repo := &dummyPlugin{
		name: "git-workspace",
		kind: "git-repo",
		caps: []Capability{{Name: "fs.write", Operations: []string{"write"}, Risk: RiskMutating}},
	}
	_ = reg.Register(repo)
	leases := NewMemLeases()
	rt := NewRouter(reg, AskOnMutation{}, leases)
	ctx := context.Background()

	_, _, err := rt.Open(ctx, OpenRequest{Agent: "w1", Resource: Resource{Kind: "git-repo", ID: "/r"}, Capability: "fs.write"})
	if !errors.Is(err, ErrApprovalRequired) {
		t.Fatalf("expected ErrApprovalRequired, got %v", err)
	}
	active, _ := leases.Active(ctx, Resource{Kind: "git-repo", ID: "/r"})
	if len(active) != 0 {
		t.Fatalf("approval gate should not leave a lease behind: %+v", active)
	}
	if repo.opens != 0 {
		t.Fatalf("plugin should not be opened when policy asks: opens=%d", repo.opens)
	}
}
