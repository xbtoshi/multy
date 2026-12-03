package core

import (
	"context"
	"fmt"
)

// Resource is a thing work can be done to: a git repository, a phone, a
// browser session, a VM, a database. The core treats it as opaque identity
// plus a kind that plugins claim.
type Resource struct {
	ID       string            `json:"id"`
	Kind     string            `json:"kind"`
	Metadata map[string]string `json:"metadata,omitempty"`
}

// Key is the stable identity used for lease bookkeeping.
func (r Resource) Key() string { return r.Kind + "\x00" + r.ID }

func (r Resource) String() string {
	if r.ID == "" {
		return r.Kind
	}
	return r.Kind + "/" + r.ID
}

// Validate rejects resources that cannot be routed or leased.
func (r Resource) Validate() error {
	if r.Kind == "" {
		return fmt.Errorf("core: resource kind is required")
	}
	if r.ID == "" {
		return fmt.Errorf("core: resource id is required")
	}
	return nil
}

// ResourceProvider answers "what exists?". A plugin that only supplies tools
// (for example an MCP server) may return a nil ResourceProvider; the caller
// then addresses a synthetic resource whose kind the plugin declared.
type ResourceProvider interface {
	ListResources(ctx context.Context) ([]Resource, error)
	GetResource(ctx context.Context, id string) (Resource, error)
}
