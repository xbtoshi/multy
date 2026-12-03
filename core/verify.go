package core

import (
	"context"
	"encoding/json"
)

// Verdict is a verifier's structured conclusion.
type Verdict string

const (
	VerdictPass         Verdict = "pass"
	VerdictFail         Verdict = "fail"
	VerdictInconclusive Verdict = "inconclusive"
)

// Finding is a code/device-level observation with a stable identity, used by
// verifiers to report what they checked.
type Finding struct {
	ID       string `json:"id"`
	Title    string `json:"title"`
	Severity string `json:"severity,omitempty"`
	// Where is a free-form location: "path:line", "module#symbol",
	// "device/app#screen", etc. The core does not interpret it.
	Where   string `json:"where,omitempty"`
	Summary string `json:"summary,omitempty"`
}

// VerificationInput is everything a verifier needs. It deliberately does NOT
// include the producer's transcript: verification is independent, not a
// re-run of the worker's reasoning.
type VerificationInput struct {
	Goal     string          `json:"goal"`
	Criteria []string        `json:"criteria"`
	Artifact Artifact        `json:"artifact"`
	Baseline *Artifact       `json:"baseline,omitempty"`
	Metadata json.RawMessage `json:"metadata,omitempty"`
}

// VerificationResult is the verifier's structured verdict. The orchestrator
// gates merge/completion on Verdict == VerdictPass.
type VerificationResult struct {
	Verdict  Verdict       `json:"verdict"`
	Findings []Finding     `json:"findings,omitempty"`
	Evidence []ArtifactRef `json:"evidence,omitempty"`
	Summary  string        `json:"summary,omitempty"`
	Duration int64         `json:"duration_ms,omitempty"`
}

// Verifier checks a candidate artifact against acceptance criteria.
type Verifier interface {
	Name() string
	Verify(ctx context.Context, in VerificationInput) (VerificationResult, error)
}

// VerifierFunc adapts a function to Verifier.
type VerifierFunc struct {
	N string
	F func(ctx context.Context, in VerificationInput) (VerificationResult, error)
}

func (v VerifierFunc) Name() string { return v.N }
func (v VerifierFunc) Verify(ctx context.Context, in VerificationInput) (VerificationResult, error) {
	return v.F(ctx, in)
}

// VerifierRegistry resolves verifiers by name.
type VerifierRegistry struct {
	verifiers map[string]Verifier
}

func NewVerifierRegistry() *VerifierRegistry {
	return &VerifierRegistry{verifiers: map[string]Verifier{}}
}

func (r *VerifierRegistry) Register(v Verifier) {
	r.verifiers[v.Name()] = v
}

func (r *VerifierRegistry) Get(name string) (Verifier, bool) {
	v, ok := r.verifiers[name]
	return v, ok
}
