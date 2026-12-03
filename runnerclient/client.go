// Package runnerclient is the Go control plane's client for the multy runner
// protocol (docs/RUNNER-PROTOCOL.md). It speaks length-prefixed JSON over the
// runner's Unix socket.
//
// The client is deliberately small: it implements core.MCPClient-shaped
// request/response, and adapts a runner session to a core.Session so the
// orchestrator can treat a Rust-hosted device exactly like a local plugin.
package runnerclient

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Autumn-27/artex/core"
)

const defaultCallTimeout = 15 * time.Second

// Client is one connection to a runner.
type Client struct {
	conn net.Conn
	mu   sync.Mutex
	seq  atomic.Uint64
}

// NewClient wraps an established connection (e.g. from net.DialTimeout).
func NewClient(conn net.Conn) *Client { return &Client{conn: conn} }

// DefaultSocket returns ~/.multy/runner.sock.
func DefaultSocket() string {
	if p := os.Getenv("MULTY_RUNNER_SOCKET"); p != "" {
		return p
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".multy", "runner.sock")
}

// Dial connects to a runner socket.
func Dial(path string) (*Client, error) {
	conn, err := net.Dial("unix", path)
	if err != nil {
		return nil, err
	}
	return &Client{conn: conn}, nil
}

func (c *Client) Close() error { return c.conn.Close() }

type rpcRequest struct {
	V      int             `json:"v"`
	ID     string          `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params,omitempty"`
	Auth   *rpcAuth        `json:"auth,omitempty"`
}

type rpcAuth struct {
	LeaseID string `json:"lease_id"`
	Fence   uint64 `json:"fence"`
}

type rpcResponse struct {
	V      int             `json:"v"`
	ID     string          `json:"id"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func (e *rpcError) Error() string { return e.Code + ": " + e.Message }

// call sends one request and waits for its response. The runner is
// request/response per frame; concurrent callers are serialized. A deadline is
// always applied: ctx's deadline if set, otherwise defaultCallTimeout. This
// prevents a wedged runner from blocking every caller forever.
func (c *Client) call(ctx context.Context, method string, params any, auth *rpcAuth, out any) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	deadline, ok := ctx.Deadline()
	if !ok {
		deadline = time.Now().Add(defaultCallTimeout)
	}
	_ = c.conn.SetDeadline(deadline)
	id := fmt.Sprintf("%d", c.seq.Add(1))
	var raw json.RawMessage
	if params != nil {
		b, err := json.Marshal(params)
		if err != nil {
			return err
		}
		raw = b
	}
	req := rpcRequest{V: 0, ID: id, Method: method, Params: raw, Auth: auth}
	body, err := json.Marshal(req)
	if err != nil {
		return err
	}
	frame := make([]byte, 4+len(body))
	binary.BigEndian.PutUint32(frame[:4], uint32(len(body)))
	copy(frame[4:], body)
	if _, err := c.conn.Write(frame); err != nil {
		return err
	}
	var header [4]byte
	if _, err := io.ReadFull(c.conn, header[:]); err != nil {
		return err
	}
	n := binary.BigEndian.Uint32(header[:])
	if n > 16*1024*1024 {
		return fmt.Errorf("runnerclient: frame too large: %d", n)
	}
	resp := make([]byte, n)
	if _, err := io.ReadFull(c.conn, resp); err != nil {
		return err
	}
	var r rpcResponse
	if err := json.Unmarshal(resp, &r); err != nil {
		return err
	}
	if r.Error != nil {
		return r.Error
	}
	if out != nil {
		return json.Unmarshal(r.Result, out)
	}
	return nil
}

// Info is the runner.info result.
type Info struct {
	Version     string   `json:"version"`
	Protocol    int      `json:"protocol"`
	Platform    string   `json:"platform"`
	Drivers     []string `json:"drivers"`
	Permissions []struct {
		Name    string  `json:"name"`
		Granted bool    `json:"granted"`
		Detail  *string `json:"detail"`
	} `json:"permissions"`
}

func (c *Client) Info(ctx context.Context) (Info, error) {
	var out Info
	return out, c.call(ctx, "runner.info", nil, nil, &out)
}

type resourceList struct {
	Resources []core.Resource `json:"resources"`
}

func (c *Client) Resources(ctx context.Context) ([]core.Resource, error) {
	var out resourceList
	return out.Resources, c.call(ctx, "resource.list", nil, nil, &out)
}

// Capabilities asks the runner what operations a resource supports. This is
// the authoritative source; the control plane should not hard-code it.
func (c *Client) Capabilities(ctx context.Context, resource core.Resource) ([]core.Capability, error) {
	var out struct {
		Capabilities []struct {
			Name       string   `json:"name"`
			Operations []string `json:"operations"`
			Risk       string   `json:"risk"`
		} `json:"capabilities"`
	}
	if err := c.call(ctx, "resource.capabilities", map[string]any{"id": resource.ID}, nil, &out); err != nil {
		return nil, err
	}
	caps := make([]core.Capability, 0, len(out.Capabilities))
	for _, c := range out.Capabilities {
		risk := core.RiskReadOnly
		switch c.Risk {
		case "mutating":
			risk = core.RiskMutating
		case "privileged":
			risk = core.RiskPrivileged
		}
		caps = append(caps, core.Capability{
			Name:       c.Name,
			Operations: c.Operations,
			Risk:       risk,
		})
	}
	return caps, nil
}

// OpenSession opens a runner session and returns a core.Session bound to it.
// The lease/fence travels with the session; every invocation re-checks it.
func (c *Client) OpenSession(ctx context.Context, resource core.Resource, capability, leaseID string, fence uint64) (core.Session, error) {
	var out struct {
		SessionID string `json:"session_id"`
	}
	params := map[string]any{"resource": resource.ID, "capability": capability}
	auth := &rpcAuth{LeaseID: leaseID, Fence: fence}
	if err := c.call(ctx, "session.open", params, auth, &out); err != nil {
		return nil, err
	}
	return &session{
		id:       out.SessionID,
		resource: resource,
		client:   c,
		cap:      capability,
		leaseID:  leaseID,
		fence:    fence,
	}, nil
}

type session struct {
	id       string
	resource core.Resource
	client   *Client
	cap      string
	leaseID  string
	fence    uint64
	closed   bool
}

func (s *session) ID() string              { return s.id }
func (s *session) Resource() core.Resource { return s.resource }

func (s *session) Invoke(ctx context.Context, in core.Invocation) (core.Result, error) {
	if s.closed {
		return core.Result{}, core.ErrSessionClosed
	}
	params := map[string]any{
		"session_id": s.id,
		"call": map[string]any{
			"capability": in.Capability,
			"operation":  in.Operation,
			"input":      in.Input,
		},
	}
	auth := &rpcAuth{LeaseID: s.leaseID, Fence: s.fence}
	var out struct {
		Output   json.RawMessage `json:"output"`
		ExitCode *int            `json:"exit_code"`
	}
	if err := s.client.call(ctx, "session.invoke", params, auth, &out); err != nil {
		return core.Result{}, err
	}
	return core.Result{Output: out.Output, ExitCode: out.ExitCode}, nil
}

func (s *session) Observe(ctx context.Context) (core.Observation, error) {
	if s.closed {
		return core.Observation{}, core.ErrSessionClosed
	}
	params := map[string]any{"session_id": s.id}
	auth := &rpcAuth{LeaseID: s.leaseID, Fence: s.fence}
	var out struct {
		Kind string          `json:"kind"`
		Data json.RawMessage `json:"data"`
	}
	if err := s.client.call(ctx, "session.observe", params, auth, &out); err != nil {
		return core.Observation{}, err
	}
	return core.Observation{Kind: out.Kind, Data: out.Data}, nil
}

func (s *session) Artifacts(context.Context) ([]core.Artifact, error) { return nil, nil }

func (s *session) Close(context.Context) error {
	if s.closed {
		return nil
	}
	s.closed = true
	params := map[string]any{"session_id": s.id}
	auth := &rpcAuth{LeaseID: s.leaseID, Fence: s.fence}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return s.client.call(ctx, "session.close", params, auth, nil)
}

var _ core.Session = (*session)(nil)
