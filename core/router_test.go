package core

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

// fakePlugin is a controllable plugin for router/registry tests.
type fakePlugin struct {
	name  string
	kinds []string
	caps  []Capability
	open  func(ctx context.Context, r Resource, g Grant) (Session, error)
}

func (p *fakePlugin) Name() string    { return p.name }
func (p *fakePlugin) Kinds() []string { return p.kinds }
func (p *fakePlugin) Capabilities(context.Context, Resource) ([]Capability, error) {
	return p.caps, nil
}
func (p *fakePlugin) OpenSession(ctx context.Context, r Resource, g Grant) (Session, error) {
	return p.open(ctx, r, g)
}

type fakeSession struct {
	id       string
	resource Resource
	grant    Grant
	invoked  []Invocation
	closed   bool
}

func (s *fakeSession) ID() string         { return s.id }
func (s *fakeSession) Resource() Resource { return s.resource }
func (s *fakeSession) Invoke(_ context.Context, in Invocation) (Result, error) {
	s.invoked = append(s.invoked, in)
	return Result{Output: json.RawMessage(`{"ok":true}`)}, nil
}
func (s *fakeSession) Observe(context.Context) (Observation, error)  { return Observation{}, nil }
func (s *fakeSession) Artifacts(context.Context) ([]Artifact, error) { return nil, nil }
func (s *fakeSession) Close(context.Context) error                   { s.closed = true; return nil }

func newTestRouter(t *testing.T, pol Policy) (*Router, *fakeSession, *fakePlugin) {
	t.Helper()
	reg := NewRegistry()
	sess := &fakeSession{}
	plugin := &fakePlugin{
		name:  "git",
		kinds: []string{"git-repo"},
		caps: []Capability{
			{Name: "fs.read", Operations: []string{"read", "list"}, Risk: RiskReadOnly},
			{Name: "fs.write", Operations: []string{"write"}, Risk: RiskMutating},
		},
		open: func(_ context.Context, r Resource, g Grant) (Session, error) {
			sess.id = "s1"
			sess.resource = r
			sess.grant = g
			return sess, nil
		},
	}
	if err := reg.Register(plugin); err != nil {
		t.Fatal(err)
	}
	return NewRouter(reg, pol, NewMemLeases()), sess, plugin
}

func TestRouterOpensReadOnlySession(t *testing.T) {
	rt, sess, _ := newTestRouter(t, ReadOnlyPolicy{})
	_, lease, err := rt.Open(context.Background(), OpenRequest{
		Agent:      "worker-1",
		Resource:   testResource("/repo"),
		Capability: "fs.read",
	})
	if err != nil {
		t.Fatal(err)
	}
	if lease.ID == "" || lease.Fence == 0 {
		t.Fatalf("expected lease with fence, got %+v", lease)
	}
	if !sess.grant.Allows("fs.read") {
		t.Fatalf("grant missing capability: %+v", sess.grant)
	}
}

func TestRouterDeniesMutatingUnderReadOnlyPolicy(t *testing.T) {
	rt, _, _ := newTestRouter(t, ReadOnlyPolicy{})
	_, _, err := rt.Open(context.Background(), OpenRequest{
		Agent:      "worker-1",
		Resource:   testResource("/repo"),
		Capability: "fs.write",
	})
	if !errors.Is(err, ErrDenied) {
		t.Fatalf("expected ErrDenied, got %v", err)
	}
}

func TestRouterAskPolicyReturnsApprovalRequired(t *testing.T) {
	rt, _, _ := newTestRouter(t, AskOnMutation{})
	_, _, err := rt.Open(context.Background(), OpenRequest{
		Agent:      "worker-1",
		Resource:   testResource("/repo"),
		Capability: "fs.write",
	})
	if !errors.Is(err, ErrApprovalRequired) {
		t.Fatalf("expected ErrApprovalRequired, got %v", err)
	}
}

func TestRouterRejectsUnknownCapability(t *testing.T) {
	rt, _, _ := newTestRouter(t, AllowAll{})
	_, _, err := rt.Open(context.Background(), OpenRequest{
		Agent:      "worker-1",
		Resource:   testResource("/repo"),
		Capability: "device.tap",
	})
	if !errors.Is(err, ErrNoCapability) {
		t.Fatalf("expected ErrNoCapability, got %v", err)
	}
}

func TestRouterFencesStaleMutations(t *testing.T) {
	rt, _, _ := newTestRouter(t, AllowAll{})
	ctx := context.Background()
	sess, lease, err := rt.Open(ctx, OpenRequest{Agent: "w1", Resource: testResource("/repo"), Capability: "fs.read"})
	if err != nil {
		t.Fatal(err)
	}
	// force-release the lease behind the session's back
	if err := rt.Leases.Release(ctx, lease.ID, lease.Fence); err != nil {
		t.Fatal(err)
	}
	_, err = sess.Invoke(ctx, Invocation{Capability: "fs.read", Operation: "read"})
	if !errors.Is(err, ErrLeaseExpired) {
		t.Fatalf("expected ErrLeaseExpired after lease loss, got %v", err)
	}
}

func TestRegistryRejectsDuplicateKind(t *testing.T) {
	reg := NewRegistry()
	p1 := &fakePlugin{name: "a", kinds: []string{"git-repo"}}
	p2 := &fakePlugin{name: "b", kinds: []string{"git-repo"}}
	if err := reg.Register(p1); err != nil {
		t.Fatal(err)
	}
	if err := reg.Register(p2); err == nil {
		t.Fatal("expected duplicate-kind error")
	}
}

func TestScopesOverlap(t *testing.T) {
	cases := []struct {
		a, b string
		want bool
	}{
		{"", "anything", true},
		{"pkg", "pkg", true},
		{"pkg", "pkg/auth", true},
		{"pkg/auth", "pkg", true},
		{"pkg/auth", "pkg/web", false},
		{"pkg/auth", "pkg/authz", false}, // not a path-segment prefix
	}
	for _, c := range cases {
		if got := scopesOverlap(c.a, c.b); got != c.want {
			t.Errorf("scopesOverlap(%q,%q)=%v want %v", c.a, c.b, got, c.want)
		}
	}
}

// compile-time sanity that fakeSession satisfies Session
var _ Session = (*fakeSession)(nil)

func TestFakeSessionClose(t *testing.T) {
	s := &fakeSession{}
	if err := s.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !s.closed || !strings.Contains(s.ID(), "") {
		t.Fatal("close did not mark session")
	}
}
