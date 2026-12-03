package core

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
)

// MCPTool is the subset of the MCP tools/list shape the adapter needs. A
// plugin can populate this from any MCP client (ARTEX's mcphttp, the Norma
// mcp package, or an in-process stub).
type MCPTool struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	InputSchema json.RawMessage `json:"inputSchema,omitempty"`
}

// MCPClient is the transport contract an MCP-backed plugin uses. It mirrors
// ARTEX's mcphttp.Client (tools/list + tools/call) without importing it, so
// core stays independent.
type MCPClient interface {
	ListTools(ctx context.Context) ([]MCPTool, error)
	CallTool(ctx context.Context, name string, args json.RawMessage) (json.RawMessage, error)
	Close() error
}

// MCPPlugin exposes one MCP server as a core plugin. Every tool becomes an
// operation under a capability named "mcp.<server>". The server is treated as
// untrusted: descriptions are data, and every call still goes through the
// Router's policy and lease checks.
type MCPPlugin struct {
	name   string
	kind   string
	server string
	client MCPClient
	risk   Risk
}

func NewMCPPlugin(server, kind string, client MCPClient, risk Risk) *MCPPlugin {
	return &MCPPlugin{
		name:   "mcp-" + server,
		kind:   kind,
		server: server,
		client: client,
		risk:   risk,
	}
}

func (p *MCPPlugin) Name() string    { return p.name }
func (p *MCPPlugin) Kinds() []string { return []string{p.kind} }

func (p *MCPPlugin) Capabilities(ctx context.Context, _ Resource) ([]Capability, error) {
	tools, err := p.client.ListTools(ctx)
	if err != nil {
		return nil, err
	}
	c := Capability{
		Name: "mcp." + p.server,
		Risk: p.risk,
	}
	for _, t := range tools {
		c.Operations = append(c.Operations, t.Name)
	}
	return []Capability{c}, nil
}

func (p *MCPPlugin) OpenSession(_ context.Context, r Resource, g Grant) (Session, error) {
	return &mcpSession{
		id:       p.name + "/" + r.ID,
		resource: r,
		client:   p.client,
		capName:  "mcp." + p.server,
		grant:    g,
	}, nil
}

type mcpSession struct {
	id       string
	resource Resource
	client   MCPClient
	capName  string
	grant    Grant
	closed   bool
}

func (s *mcpSession) ID() string         { return s.id }
func (s *mcpSession) Resource() Resource { return s.resource }

func (s *mcpSession) Invoke(ctx context.Context, in Invocation) (Result, error) {
	if s.closed {
		return Result{}, ErrSessionClosed
	}
	if in.Capability != s.capName {
		return Result{}, fmt.Errorf("%w: %s", ErrNoCapability, in.Capability)
	}
	out, err := s.client.CallTool(ctx, in.Operation, in.Input)
	if err != nil {
		return Result{}, err
	}
	return Result{Output: out}, nil
}

func (s *mcpSession) Observe(context.Context) (Observation, error) {
	return Observation{}, fmt.Errorf("mcp sessions do not observe resources")
}

func (s *mcpSession) Artifacts(context.Context) ([]Artifact, error) {
	return nil, nil
}

func (s *mcpSession) Close(context.Context) error {
	if s.closed {
		return nil
	}
	s.closed = true
	return s.client.Close()
}

// ToolName follows the mcp__<server>__<tool> convention used by ARTEX/Norma.
func (p *MCPPlugin) ToolName(tool string) string {
	return "mcp__" + p.server + "__" + strings.TrimPrefix(tool, "mcp__"+p.server+"__")
}

// Ensure the adapter is usable as a Session at compile time.
var _ Session = (*mcpSession)(nil)
var _ Plugin = (*MCPPlugin)(nil)
