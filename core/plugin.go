package core

import (
	"context"
	"fmt"
	"sync"
)

// Plugin is the unit of extension. A plugin claims one or more resource kinds
// and provides capabilities + sessions for them.
type Plugin interface {
	Name() string
	Kinds() []string
	Capabilities(ctx context.Context, r Resource) ([]Capability, error)
	OpenSession(ctx context.Context, r Resource, g Grant) (Session, error)
}

// Registry holds plugins and resolves capabilities across them.
type Registry struct {
	mu      sync.RWMutex
	plugins map[string]Plugin
	kinds   map[string]Plugin
}

func NewRegistry() *Registry {
	return &Registry{plugins: map[string]Plugin{}, kinds: map[string]Plugin{}}
}

func (r *Registry) Register(p Plugin) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if p == nil {
		return fmt.Errorf("core: nil plugin")
	}
	if _, exists := r.plugins[p.Name()]; exists {
		return fmt.Errorf("core: plugin %q already registered", p.Name())
	}
	for _, k := range p.Kinds() {
		if _, exists := r.kinds[k]; exists {
			return fmt.Errorf("core: resource kind %q already claimed", k)
		}
	}
	r.plugins[p.Name()] = p
	for _, k := range p.Kinds() {
		r.kinds[k] = p
	}
	return nil
}

func (r *Registry) pluginFor(kind string) (Plugin, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	p, ok := r.kinds[kind]
	return p, ok
}

// Resolve finds the plugin that provides capability for the resource.
func (r *Registry) Resolve(ctx context.Context, resource Resource, capability string) (Plugin, Capability, error) {
	p, ok := r.pluginFor(resource.Kind)
	if !ok {
		return nil, Capability{}, fmt.Errorf("%w: %s", ErrNoPlugin, resource)
	}
	caps, err := p.Capabilities(ctx, resource)
	if err != nil {
		return nil, Capability{}, err
	}
	for _, c := range caps {
		if c.Name == capability {
			return p, c, nil
		}
	}
	return nil, Capability{}, fmt.Errorf("%w: %s on %s", ErrNoCapability, capability, resource)
}

// Plugins returns a snapshot of registered plugins.
func (r *Registry) Plugins() []Plugin {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]Plugin, 0, len(r.plugins))
	for _, p := range r.plugins {
		out = append(out, p)
	}
	return out
}
