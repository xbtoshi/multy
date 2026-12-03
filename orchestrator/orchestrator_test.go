package orchestrator

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/Autumn-27/artex/core"
)

type stubPlugin struct {
	name string
	kind string
	caps []core.Capability
}

func (p *stubPlugin) Name() string    { return p.name }
func (p *stubPlugin) Kinds() []string { return []string{p.kind} }
func (p *stubPlugin) Capabilities(context.Context, core.Resource) ([]core.Capability, error) {
	return p.caps, nil
}
func (p *stubPlugin) OpenSession(_ context.Context, r core.Resource, g core.Grant) (core.Session, error) {
	return &stubSession{id: p.name + "/" + g.LeaseID, resource: r, grant: g}, nil
}

type stubSession struct {
	id       string
	resource core.Resource
	grant    core.Grant
	closed   bool
}

func (s *stubSession) ID() string                         { return s.id }
func (s *stubSession) Resource() core.Resource            { return s.resource }
func (s *stubSession) Observe(context.Context) (core.Observation, error) { return core.Observation{}, nil }
func (s *stubSession) Artifacts(context.Context) ([]core.Artifact, error) { return nil, nil }
func (s *stubSession) Close(context.Context) error        { s.closed = true; return nil }
func (s *stubSession) Invoke(context.Context, core.Invocation) (core.Result, error) {
	return core.Result{}, nil
}

func newTestOrchestrator(t *testing.T) (*Orchestrator, *core.MemLeases) {
	t.Helper()
	reg := core.NewRegistry()
	if err := reg.Register(&stubPlugin{
		name: "git",
		kind: "git-repo",
		caps: []core.Capability{
			{Name: "fs.read", Operations: []string{"read"}, Risk: core.RiskReadOnly},
			{Name: "fs.write", Operations: []string{"write"}, Risk: core.RiskMutating},
		},
	}); err != nil {
		t.Fatal(err)
	}
	leases := core.NewMemLeases()
	o, err := New(Config{
		Registry: reg,
		Policy:   core.AllowAll{},
		Leases:   leases,
		Evidence: core.NewFileSink(t.TempDir()),
	})
	if err != nil {
		t.Fatal(err)
	}
	return o, leases
}

func TestAssignAndRelease(t *testing.T) {
	o, leases := newTestOrchestrator(t)
	ctx := context.Background()
	r := core.Resource{Kind: "git-repo", ID: "/repo"}

	a, err := o.Assign(ctx, Request{IntentID: 1, Agent: "w1", Resource: r, Capability: "fs.write", Scope: "pkg"})
	if err != nil {
		t.Fatal(err)
	}
	if a.Lease.ID == "" {
		t.Fatal("expected a lease")
	}
	active, _ := leases.Active(ctx, r)
	if len(active) != 1 {
		t.Fatalf("expected 1 active lease, got %d", len(active))
	}
	if err := o.Release(ctx, 1); err != nil {
		t.Fatal(err)
	}
	active, _ = leases.Active(ctx, r)
	if len(active) != 0 {
		t.Fatalf("release should free the lease, got %d", len(active))
	}
	if _, ok := o.ActiveFor(1); ok {
		t.Fatal("release should forget the assignment")
	}
}

func TestAssignConflictAcrossIntents(t *testing.T) {
	o, _ := newTestOrchestrator(t)
	ctx := context.Background()
	r := core.Resource{Kind: "git-repo", ID: "/repo"}

	if _, err := o.Assign(ctx, Request{IntentID: 1, Agent: "w1", Resource: r, Capability: "fs.write"}); err != nil {
		t.Fatal(err)
	}
	_, err := o.Assign(ctx, Request{IntentID: 2, Agent: "w2", Resource: r, Capability: "fs.write"})
	if !errors.Is(err, core.ErrLeaseConflict) {
		t.Fatalf("expected ErrLeaseConflict, got %v", err)
	}
}

func TestReadIntentsShareRepository(t *testing.T) {
	o, _ := newTestOrchestrator(t)
	ctx := context.Background()
	r := core.Resource{Kind: "git-repo", ID: "/repo"}

	for i := int64(1); i <= 3; i++ {
		if _, err := o.Assign(ctx, Request{
			IntentID: i, Agent: "reader", Resource: r, Capability: "fs.read", Mode: core.ConstraintSharedRead,
		}); err != nil {
			t.Fatalf("reader %d: %v", i, err)
		}
	}
}

func TestGateRequiresVerifier(t *testing.T) {
	o, _ := newTestOrchestrator(t)
	ctx := context.Background()

	err := o.Gate(ctx, VerificationRequest{Verifier: "missing"})
	if err == nil || !strings.Contains(err.Error(), "not registered") {
		t.Fatalf("expected missing verifier error, got %v", err)
	}
}

func TestGateVerdicts(t *testing.T) {
	for _, tc := range []struct {
		verdict core.Verdict
		want    string
	}{
		{core.VerdictPass, ""},
		{core.VerdictFail, "verification failed"},
		{core.VerdictInconclusive, "inconclusive"},
	} {
		reg := core.NewVerifierRegistry()
		reg.Register(core.VerifierFunc{N: "stub", F: func(context.Context, core.VerificationInput) (core.VerificationResult, error) {
			return core.VerificationResult{Verdict: tc.verdict, Summary: "because"}, nil
		}})
		o, _ := New(Config{
			Registry: core.NewRegistry(),
			Policy:   core.AllowAll{},
			Verifier: reg,
		})
		err := o.Gate(context.Background(), VerificationRequest{Verifier: "stub"})
		if tc.want == "" && err != nil {
			t.Fatalf("pass should return nil, got %v", err)
		}
		if tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
			t.Fatalf("verdict %s: expected %q, got %v", tc.verdict, tc.want, err)
		}
	}
}

func TestPutEvidence(t *testing.T) {
	o, _ := newTestOrchestrator(t)
	ctx := context.Background()
	a, err := o.PutEvidence(ctx, "test-log", "verifier", "git-repo//repo", []byte("PASS\n"), map[string]string{"intent": "1"})
	if err != nil {
		t.Fatal(err)
	}
	if a.SHA256 == "" || a.Size != 5 {
		t.Fatalf("bad artifact: %+v", a)
	}
	if err := o.cfg.Evidence.Verify(ctx, a.ID); err != nil {
		t.Fatalf("stored evidence should verify: %v", err)
	}
}

func TestReleaseAll(t *testing.T) {
	o, leases := newTestOrchestrator(t)
	ctx := context.Background()
	for i := int64(1); i <= 3; i++ {
		r := core.Resource{Kind: "git-repo", ID: "/r" + string(rune('0'+i))}
		if _, err := o.Assign(ctx, Request{IntentID: i, Agent: "w", Resource: r, Capability: "fs.write"}); err != nil {
			t.Fatal(err)
		}
	}
	o.ReleaseAll(ctx)
	active, _ := leases.Active(ctx, core.Resource{})
	if len(active) != 0 {
		t.Fatalf("ReleaseAll left %d leases", len(active))
	}
}