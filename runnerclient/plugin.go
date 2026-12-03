package runnerclient

import (
	"context"
	"fmt"
	"sync"

	"github.com/Autumn-27/artex/core"
)

// Plugin adapts a runner connection to core.Plugin. One plugin instance covers
// all resource kinds the runner advertises; each session is a runner session.
type Plugin struct {
	client *Client
	name   string

	mu    sync.Mutex
	kinds map[string]bool
}

// NewPlugin wraps a connected runner client.
func NewPlugin(name string, client *Client) *Plugin {
	return &Plugin{client: client, name: name, kinds: map[string]bool{}}
}

func (p *Plugin) Name() string { return p.name }

func (p *Plugin) Kinds() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]string, 0, len(p.kinds))
	for k := range p.kinds {
		out = append(out, k)
	}
	return out
}

// Refresh discovers the resource kinds the runner currently exposes.
func (p *Plugin) Refresh(ctx context.Context) error {
	resources, err := p.client.Resources(ctx)
	if err != nil {
		return err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.kinds = map[string]bool{}
	for _, r := range resources {
		p.kinds[r.Kind] = true
	}
	return nil
}

func (p *Plugin) Capabilities(ctx context.Context, r core.Resource) ([]core.Capability, error) {
	// The runner does not expose a capabilities method in v0; the control
	// plane uses a static map per kind. This is where a future
	// `resource.capabilities` RPC plugs in.
	switch r.Kind {
	case "local-workspace":
		return []core.Capability{
			{Name: "fs.read", Operations: []string{"read", "list", "search"}, Risk: core.RiskReadOnly, Constraints: []core.Constraint{{Mode: core.ConstraintSharedRead}}},
			{Name: "fs.write", Operations: []string{"write", "edit"}, Risk: core.RiskMutating, Constraints: []core.Constraint{{Mode: core.ConstraintExclusive}}},
			{Name: "command.run", Operations: []string{"run"}, Risk: core.RiskMutating, Constraints: []core.Constraint{{Mode: core.ConstraintExclusive}}},
		}, nil
	default:
		return nil, fmt.Errorf("%w: runner kind %s", core.ErrNoCapability, r.Kind)
	}
}

func (p *Plugin) OpenSession(ctx context.Context, r core.Resource, g core.Grant) (core.Session, error) {
	cap := ""
	if len(g.Capabilities) > 0 {
		cap = g.Capabilities[0]
	}
	return p.client.OpenSession(ctx, r, cap, g.LeaseID, g.Fence)
}

var _ core.Plugin = (*Plugin)(nil)
