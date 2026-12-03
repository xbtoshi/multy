// Package orchestrator is multy's scheduling layer above the ARTEX engine.
//
// It composes the target-agnostic core (resources, capabilities, leases,
// policy, evidence) with concrete plugins and turns the engine's intents into
// authorized, isolated work sessions. It deliberately does not import
// server/agent/db: the engine calls into this package through a narrow hook,
// not the other way around.
//
// The orchestrator owns:
//   - the plugin registry and capability router (who may do what)
//   - resource leases (worktree-per-intent, device sessions, benchmarks)
//   - the verification gate (a mutating result is not done until verified)
//   - artifact production and evidence binding
package orchestrator

import (
	"bytes"
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/Autumn-27/artex/core"
)

// Config wires an Orchestrator.
type Config struct {
	Registry *core.Registry
	Policy   core.Policy
	Leases   core.LeaseManager
	Evidence core.ArtifactSink
	Verifier *core.VerifierRegistry
	// DefaultLeaseTTL bounds a session if the caller does not renew. Zero
	// means no expiry (the caller must close the session).
	DefaultLeaseTTL time.Duration
}

// Orchestrator is safe for concurrent use.
type Orchestrator struct {
	cfg    Config
	router *core.Router

	mu     sync.Mutex
	active map[int64]*Assignment // intentID -> assignment
}

// Assignment is one intent's authorized workspace.
type Assignment struct {
	IntentID int64
	Resource core.Resource
	Session  core.Session
	Lease    core.Lease
	// Close releases the session and lease. Callers must call it.
	Close func(context.Context) error
}

func New(cfg Config) (*Orchestrator, error) {
	if cfg.Registry == nil {
		return nil, fmt.Errorf("orchestrator: registry is required")
	}
	if cfg.Policy == nil {
		cfg.Policy = core.ReadOnlyPolicy{}
	}
	if cfg.Leases == nil {
		cfg.Leases = core.NewMemLeases()
	}
	if cfg.Verifier == nil {
		cfg.Verifier = core.NewVerifierRegistry()
	}
	return &Orchestrator{
		cfg:    cfg,
		router: core.NewRouter(cfg.Registry, cfg.Policy, cfg.Leases),
		active: map[int64]*Assignment{},
	}, nil
}

// Request describes the work an intent needs.
type Request struct {
	IntentID   int64
	Agent      string
	Resource   core.Resource
	Capability string
	Scope      string
	Mode       core.ConstraintMode
	Capacity   int
}

// Assign opens an isolated, authorized session for an intent. The caller must
// release it with Release (or the returned Assignment.Close).
func (o *Orchestrator) Assign(ctx context.Context, req Request) (*Assignment, error) {
	sess, lease, err := o.router.Open(ctx, core.OpenRequest{
		Agent:      req.Agent,
		Resource:   req.Resource,
		Capability: req.Capability,
		Mode:       req.Mode,
		Scope:      req.Scope,
		Capacity:   req.Capacity,
		TTL:        o.cfg.DefaultLeaseTTL,
	})
	if err != nil {
		return nil, err
	}
	a := &Assignment{
		IntentID: req.IntentID,
		Resource: req.Resource,
		Session:  sess,
		Lease:    lease,
	}
	a.Close = func(ctx context.Context) error {
		o.mu.Lock()
		delete(o.active, req.IntentID)
		o.mu.Unlock()
		return sess.Close(ctx)
	}
	o.mu.Lock()
	o.active[req.IntentID] = a
	o.mu.Unlock()
	return a, nil
}

// ActiveFor returns the current assignment for an intent, if any.
func (o *Orchestrator) ActiveFor(intentID int64) (*Assignment, bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	a, ok := o.active[intentID]
	return a, ok
}

// Release closes and forgets an intent's assignment.
func (o *Orchestrator) Release(ctx context.Context, intentID int64) error {
	o.mu.Lock()
	a := o.active[intentID]
	o.mu.Unlock()
	if a == nil {
		return nil
	}
	return a.Close(ctx)
}

// ReleaseAll closes every active assignment (shutdown).
func (o *Orchestrator) ReleaseAll(ctx context.Context) {
	o.mu.Lock()
	ids := make([]int64, 0, len(o.active))
	for id := range o.active {
		ids = append(ids, id)
	}
	o.mu.Unlock()
	for _, id := range ids {
		_ = o.Release(ctx, id)
	}
}

// VerificationRequest asks the gate to check a candidate artifact.
type VerificationRequest struct {
	Verifier string
	Goal     string
	Criteria []string
	Artifact core.Artifact
	Baseline *core.Artifact
	Metadata []byte
}

// Verify runs a verifier and returns its structured verdict.
func (o *Orchestrator) Verify(ctx context.Context, req VerificationRequest) (core.VerificationResult, error) {
	v, ok := o.cfg.Verifier.Get(req.Verifier)
	if !ok {
		return core.VerificationResult{}, fmt.Errorf("orchestrator: verifier %q not registered", req.Verifier)
	}
	return v.Verify(ctx, core.VerificationInput{
		Goal:     req.Goal,
		Criteria: req.Criteria,
		Artifact: req.Artifact,
		Baseline: req.Baseline,
		Metadata: req.Metadata,
	})
}

// Gate is the completion rule: a mutating result may not count as done until
// a verifier passes it. A verifier returning Inconclusive is not a pass; it
// requires a human or a retry, never silent success.
func (o *Orchestrator) Gate(ctx context.Context, req VerificationRequest) error {
	res, err := o.Verify(ctx, req)
	if err != nil {
		return err
	}
	switch res.Verdict {
	case core.VerdictPass:
		return nil
	case core.VerdictFail:
		return fmt.Errorf("verification failed: %s", res.Summary)
	default:
		return fmt.Errorf("verification inconclusive: %s", res.Summary)
	}
}

// PutEvidence stores an artifact through the configured sink.
func (o *Orchestrator) PutEvidence(ctx context.Context, kind, producer, resource string, data []byte, metadata map[string]string) (core.Artifact, error) {
	if o.cfg.Evidence == nil {
		return core.Artifact{}, fmt.Errorf("orchestrator: no evidence sink configured")
	}
	return o.cfg.Evidence.Put(ctx, kind, producer, resource, bytes.NewReader(data), metadata)
}
