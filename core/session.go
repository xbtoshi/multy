package core

import (
	"context"
	"encoding/json"
	"time"
)

// Grant is the authority a Session carries. It is issued by the Router only
// after policy approval and lease acquisition, and it is scoped to a set of
// capabilities plus a fencing token.
type Grant struct {
	LeaseID      string   `json:"lease_id,omitempty"`
	Fence        uint64   `json:"fence,omitempty"`
	Capabilities []string `json:"capabilities"`
	// Scope narrows the grant to a sub-resource (e.g. a path prefix).
	Scope     string    `json:"scope,omitempty"`
	ExpiresAt time.Time `json:"expires_at,omitempty"`
}

// Allows reports whether the grant includes capability name.
func (g Grant) Allows(name string) bool {
	for _, c := range g.Capabilities {
		if c == name {
			return true
		}
	}
	return false
}

// Invocation is one operation against a resource.
type Invocation struct {
	Capability string          `json:"capability"`
	Operation  string          `json:"operation"`
	Input      json.RawMessage `json:"input,omitempty"`
	// IdempotencyKey lets a plugin deduplicate retried mutating calls.
	IdempotencyKey string `json:"idempotency_key,omitempty"`
}

// ArtifactRef is a lightweight pointer to an artifact produced by a call.
type ArtifactRef struct {
	ID     string `json:"id,omitempty"`
	Kind   string `json:"kind,omitempty"`
	URI    string `json:"uri"`
	SHA256 string `json:"sha256,omitempty"`
	Size   int64  `json:"size,omitempty"`
}

// Result is the outcome of one invocation.
type Result struct {
	Output    json.RawMessage `json:"output,omitempty"`
	Artifacts []ArtifactRef   `json:"artifacts,omitempty"`
	ExitCode  *int            `json:"exit_code,omitempty"`
}

// Observation is a point-in-time view of a resource (device screen, repo
// status, process list). It is read-only by contract.
type Observation struct {
	Kind      string          `json:"kind"`
	Data      json.RawMessage `json:"data,omitempty"`
	Artifacts []ArtifactRef   `json:"artifacts,omitempty"`
}

// Session is an authorized channel to one resource. Implementations must be
// safe for sequential use by one holder; the lease prevents concurrent
// conflicting holders.
type Session interface {
	ID() string
	Resource() Resource
	Invoke(ctx context.Context, in Invocation) (Result, error)
	Observe(ctx context.Context) (Observation, error)
	Artifacts(ctx context.Context) ([]Artifact, error)
	Close(ctx context.Context) error
}

// SessionOpener creates sessions. It is the plugin's runtime entry point.
type SessionOpener interface {
	OpenSession(ctx context.Context, r Resource, g Grant) (Session, error)
}
