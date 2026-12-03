// Package mockphone is a deliberately trivial second plugin. Its only job is
// to prove the core abstraction is target-agnostic: if adding a device-shaped
// plugin forces changes to core, the seam is wrong.
package mockphone

import (
	"context"
	"encoding/json"

	"github.com/Autumn-27/artex/core"
)

const (
	ResourceKind = "mock-phone"
	CapObserve   = "device.observe"
	CapUI        = "device.ui"
)

type Plugin struct {
	ID string
}

func New(id string) *Plugin { return &Plugin{ID: id} }

func (p *Plugin) Name() string    { return "mock-phone" }
func (p *Plugin) Kinds() []string { return []string{ResourceKind} }

func (p *Plugin) Capabilities(context.Context, core.Resource) ([]core.Capability, error) {
	return []core.Capability{
		{
			Name:       CapObserve,
			Operations: []string{"screenshot", "ui_tree", "logs"},
			Risk:       core.RiskReadOnly,
			Constraints: []core.Constraint{
				{Mode: core.ConstraintSharedRead},
			},
		},
		{
			Name:       CapUI,
			Operations: []string{"tap", "type", "launch"},
			Risk:       core.RiskMutating,
			Constraints: []core.Constraint{
				{Mode: core.ConstraintExclusive},
			},
		},
	}, nil
}

func (p *Plugin) OpenSession(_ context.Context, r core.Resource, g core.Grant) (core.Session, error) {
	return &session{id: p.Name() + "/" + g.LeaseID, resource: r, grant: g}, nil
}

type session struct {
	id       string
	resource core.Resource
	grant    core.Grant
	taps     int
}

func (s *session) ID() string              { return s.id }
func (s *session) Resource() core.Resource { return s.resource }
func (s *session) Observe(context.Context) (core.Observation, error) {
	return core.Observation{Kind: "mock-screen", Data: json.RawMessage(`{"screen":"home"}`)}, nil
}
func (s *session) Artifacts(context.Context) ([]core.Artifact, error) { return nil, nil }
func (s *session) Close(context.Context) error                        { return nil }
func (s *session) Invoke(_ context.Context, in core.Invocation) (core.Result, error) {
	switch in.Operation {
	case "tap", "type", "launch":
		if !s.grant.Allows(CapUI) {
			return core.Result{}, core.ErrDenied
		}
		s.taps++
		return core.Result{Output: json.RawMessage(`{"ok":true}`)}, nil
	case "screenshot", "ui_tree", "logs":
		return core.Result{Output: json.RawMessage(`{"ok":true}`)}, nil
	default:
		return core.Result{}, core.ErrNoCapability
	}
}

var _ core.Plugin = (*Plugin)(nil)
var _ core.Session = (*session)(nil)
