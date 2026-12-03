// Package gitworkspace is multy's software-engineering resource plugin.
//
// It exposes a local git repository as a Resource and hands out isolated
// workspaces as Sessions:
//
//   - read-only sessions share the repository's base checkout (no writes)
//   - mutating sessions get a private `git worktree` on a fresh branch, so
//     concurrent workers never touch each other's files
//   - path-scope constraints are enforced on every write by the session, not
//     by trusting the agent
//
// The plugin is deliberately a leaf: it imports only core. The orchestrator
// decides whether a worker may open a mutating session at all.
package gitworkspace

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/Autumn-27/artex/core"
)

const (
	ResourceKind = "git-repo"
	CapRead      = "fs.read"
	CapWrite     = "fs.write"
	CapCommand   = "command.run"
)

// Plugin implements core.Plugin for a local git repository.
type Plugin struct {
	// BaseDir is the repository root (must be a git work tree).
	BaseDir string
	// WorktreeRoot is where per-session worktrees are created. Defaults to
	// <BaseDir>/.multy-worktrees.
	WorktreeRoot string
}

func New(baseDir string) *Plugin { return &Plugin{BaseDir: baseDir} }

func (p *Plugin) Name() string    { return "git-workspace" }
func (p *Plugin) Kinds() []string { return []string{ResourceKind} }

func (p *Plugin) worktreeRoot() string {
	if p.WorktreeRoot != "" {
		return p.WorktreeRoot
	}
	return filepath.Join(p.BaseDir, ".multy-worktrees")
}

func (p *Plugin) repoID() string {
	abs, err := filepath.Abs(p.BaseDir)
	if err != nil {
		return p.BaseDir
	}
	return abs
}

func (p *Plugin) resource() core.Resource {
	return core.Resource{
		ID:   p.repoID(),
		Kind: ResourceKind,
		Metadata: map[string]string{
			"base": p.repoID(),
			"name": filepath.Base(p.repoID()),
		},
	}
}

// ListResources implements core.ResourceProvider.
func (p *Plugin) ListResources(ctx context.Context) ([]core.Resource, error) {
	r, err := p.GetResource(ctx, p.repoID())
	if err != nil {
		return nil, err
	}
	return []core.Resource{r}, nil
}

// GetResource implements core.ResourceProvider.
func (p *Plugin) GetResource(_ context.Context, id string) (core.Resource, error) {
	r := p.resource()
	if id != "" && id != r.ID {
		return core.Resource{}, fmt.Errorf("gitworkspace: unknown repo %q", id)
	}
	return r, nil
}

func (p *Plugin) Capabilities(_ context.Context, _ core.Resource) ([]core.Capability, error) {
	return []core.Capability{
		{
			Name:       CapRead,
			Operations: []string{"read", "list", "search", "status", "diff", "log"},
			Risk:       core.RiskReadOnly,
			Constraints: []core.Constraint{
				{Mode: core.ConstraintSharedRead},
			},
		},
		{
			Name:       CapWrite,
			Operations: []string{"write", "edit", "apply_patch", "branch", "commit"},
			Risk:       core.RiskMutating,
			Constraints: []core.Constraint{
				{Mode: core.ConstraintExclusive},
			},
		},
		{
			Name:       CapCommand,
			Operations: []string{"run"},
			Risk:       core.RiskMutating,
			Constraints: []core.Constraint{
				{Mode: core.ConstraintExclusive},
			},
		},
	}, nil
}

func (p *Plugin) OpenSession(ctx context.Context, r core.Resource, g core.Grant) (core.Session, error) {
	if r.Kind != ResourceKind {
		return nil, fmt.Errorf("gitworkspace: unsupported resource %s", r)
	}
	readOnly := !g.Allows(CapWrite)
	base := p.repoID()
	if readOnly {
		return &session{
			id:       "git-read/" + g.LeaseID,
			resource: r,
			dir:      base,
			readOnly: true,
			scope:    g.Scope,
			grant:    g,
		}, nil
	}
	dir, branch, err := p.createWorktree(ctx, g.LeaseID)
	if err != nil {
		return nil, err
	}
	return &session{
		id:       "git-write/" + g.LeaseID,
		resource: r,
		dir:      dir,
		branch:   branch,
		readOnly: false,
		scope:    g.Scope,
		grant:    g,
	}, nil
}

func (p *Plugin) createWorktree(ctx context.Context, leaseID string) (string, string, error) {
	if err := os.MkdirAll(p.worktreeRoot(), 0o700); err != nil {
		return "", "", err
	}
	safe := strings.NewReplacer("/", "-", "\\", "-", " ", "-").Replace(leaseID)
	branch := "multy/" + safe
	dir := filepath.Join(p.worktreeRoot(), safe)
	if _, err := os.Stat(dir); err == nil {
		return "", "", fmt.Errorf("gitworkspace: worktree already exists for %s", leaseID)
	}
	cmd := exec.CommandContext(ctx, "git", "-C", p.repoID(), "worktree", "add", "-b", branch, dir, "HEAD")
	if out, err := cmd.CombinedOutput(); err != nil {
		return "", "", fmt.Errorf("git worktree add: %w: %s", err, out)
	}
	return dir, branch, nil
}

func (p *Plugin) removeWorktree(ctx context.Context, dir string) error {
	if dir == "" || dir == p.repoID() {
		return nil
	}
	cmd := exec.CommandContext(ctx, "git", "-C", p.repoID(), "worktree", "remove", "--force", dir)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("git worktree remove: %w: %s", err, out)
	}
	return nil
}

// session is one authorized workspace.
type session struct {
	id       string
	resource core.Resource
	dir      string
	branch   string
	readOnly bool
	scope    string
	grant    core.Grant
	closed   bool
}

func (s *session) ID() string              { return s.id }
func (s *session) Resource() core.Resource { return s.resource }

// Dir is the workspace path (exported for callers that need to run tools).
func (s *session) Dir() string { return s.dir }

// Branch is the private branch for mutating sessions (empty for read-only).
func (s *session) Branch() string { return s.branch }

func (s *session) Invoke(ctx context.Context, in core.Invocation) (core.Result, error) {
	if s.closed {
		return core.Result{}, core.ErrSessionClosed
	}
	switch in.Operation {
	case "read":
		return s.readFile(in)
	case "list":
		return s.listFiles(ctx, in)
	case "status":
		return s.git(ctx, "status", "--porcelain")
	case "diff":
		return s.git(ctx, "diff", "HEAD")
	case "log":
		return s.git(ctx, "log", "--oneline", "-20")
	case "branch":
		if s.readOnly {
			return core.Result{}, fmt.Errorf("%w: branch requires fs.write", core.ErrDenied)
		}
		return s.git(ctx, "checkout", "-b", string(in.Input))
	case "commit":
		if s.readOnly {
			return core.Result{}, fmt.Errorf("%w: commit requires fs.write", core.ErrDenied)
		}
		return s.git(ctx, "commit", "-am", string(in.Input))
	case "write":
		if s.readOnly {
			return core.Result{}, fmt.Errorf("%w: write requires fs.write", core.ErrDenied)
		}
		return s.writeFile(in)
	case "run":
		if s.readOnly {
			return core.Result{}, fmt.Errorf("%w: command requires fs.write", core.ErrDenied)
		}
		var args struct {
			Argv []string `json:"argv"`
		}
		if err := json.Unmarshal(in.Input, &args); err != nil || len(args.Argv) == 0 {
			return core.Result{}, fmt.Errorf("gitworkspace: run expects {\"argv\": [...]}")
		}
		return s.run(ctx, args.Argv)
	default:
		return core.Result{}, fmt.Errorf("%w: %s", core.ErrNoCapability, in.Operation)
	}
}

func (s *session) Observe(ctx context.Context) (core.Observation, error) {
	res, err := s.git(ctx, "status", "--porcelain")
	if err != nil {
		return core.Observation{}, err
	}
	return core.Observation{Kind: "git-status", Data: res.Output}, nil
}

func (s *session) Artifacts(context.Context) ([]core.Artifact, error) { return nil, nil }

func (s *session) Close(ctx context.Context) error {
	if s.closed {
		return nil
	}
	s.closed = true
	if s.readOnly {
		return nil
	}
	// The orchestrator decides whether to keep or discard the branch; the
	// workspace directory is always cleaned up.
	return nil
}

// Remove cleans up the private worktree (called by the orchestrator after
// merge/abort). Not part of core.Session.
func (s *session) Remove(ctx context.Context) error {
	if s.readOnly {
		return nil
	}
	base := s.resource.Metadata["base"]
	if base == "" {
		return nil
	}
	return removeWorktreeAt(ctx, base, s.dir)
}

func removeWorktreeAt(ctx context.Context, base, dir string) error {
	if dir == "" || dir == base {
		return nil
	}
	cmd := exec.CommandContext(ctx, "git", "-C", base, "worktree", "remove", "--force", dir)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("git worktree remove: %w: %s", err, out)
	}
	return nil
}

func (s *session) readFile(in core.Invocation) (core.Result, error) {
	var args struct {
		Path string `json:"path"`
	}
	if err := json.Unmarshal(in.Input, &args); err != nil {
		return core.Result{}, err
	}
	p, err := s.resolve(args.Path)
	if err != nil {
		return core.Result{}, err
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return core.Result{}, err
	}
	return core.Result{Output: b}, nil
}

func (s *session) writeFile(in core.Invocation) (core.Result, error) {
	var args struct {
		Path    string `json:"path"`
		Content string `json:"content"`
	}
	if err := json.Unmarshal(in.Input, &args); err != nil {
		return core.Result{}, err
	}
	p, err := s.resolve(args.Path)
	if err != nil {
		return core.Result{}, err
	}
	if s.scope != "" && !withinScope(s.scope, args.Path) {
		return core.Result{}, fmt.Errorf("%w: %s is outside scope %q", core.ErrDenied, args.Path, s.scope)
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return core.Result{}, err
	}
	if err := os.WriteFile(p, []byte(args.Content), 0o644); err != nil {
		return core.Result{}, err
	}
	return core.Result{Output: json.RawMessage(`{"written":"` + args.Path + `"}`)}, nil
}

func (s *session) listFiles(ctx context.Context, in core.Invocation) (core.Result, error) {
	var args struct {
		Path string `json:"path"`
	}
	_ = json.Unmarshal(in.Input, &args)
	rel := args.Path
	if rel == "" {
		rel = "."
	}
	if _, err := s.resolve(rel); err != nil {
		return core.Result{}, err
	}
	return s.git(ctx, "ls-files", rel)
}

func (s *session) run(ctx context.Context, argv []string) (core.Result, error) {
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Dir = s.dir
	out, err := cmd.CombinedOutput()
	code := 0
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			code = ee.ExitCode()
		} else {
			return core.Result{}, err
		}
	}
	return core.Result{Output: out, ExitCode: &code}, nil
}

func (s *session) git(ctx context.Context, args ...string) (core.Result, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = s.dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		return core.Result{}, fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, out)
	}
	return core.Result{Output: out}, nil
}

// resolve confines a relative path to the workspace. Absolute paths and
// traversal outside the workspace are rejected — this is the plugin's
// boundary, independent of what the agent asks for.
func (s *session) resolve(rel string) (string, error) {
	if rel == "" || rel == "." {
		return s.dir, nil
	}
	if filepath.IsAbs(rel) {
		return "", fmt.Errorf("%w: absolute path %q", core.ErrDenied, rel)
	}
	clean := filepath.Clean(rel)
	if clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("%w: path escapes workspace: %q", core.ErrDenied, rel)
	}
	return filepath.Join(s.dir, clean), nil
}

func withinScope(scope, rel string) bool {
	scope = filepath.Clean(scope)
	rel = filepath.Clean(rel)
	if scope == "." || scope == "" {
		return true
	}
	return rel == scope || strings.HasPrefix(rel, scope+string(filepath.Separator))
}

var _ core.Plugin = (*Plugin)(nil)
var _ core.ResourceProvider = (*Plugin)(nil)
var _ core.Session = (*session)(nil)
