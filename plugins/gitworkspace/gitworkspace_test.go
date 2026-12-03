package gitworkspace

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Autumn-27/artex/core"
)

// makeRepo creates a temp git repo with one commit.
func makeRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=test", "GIT_AUTHOR_EMAIL=t@t",
			"GIT_COMMITTER_NAME=test", "GIT_COMMITTER_EMAIL=t@t",
		)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	run("init", "-q", "-b", "main")
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run("add", ".")
	run("commit", "-q", "-m", "init")
	return dir
}

func openSession(t *testing.T, p *Plugin, capName, scope string, leaseID string) core.Session {
	t.Helper()
	return openSessionWithGrant(t, p, capName, scope, leaseID)
}

func openSessionWithGrant(t *testing.T, p *Plugin, capName, scope, leaseID string) core.Session {
	t.Helper()
	g := core.Grant{LeaseID: leaseID, Fence: 1, Capabilities: []string{capName}, Scope: scope}
	s, err := p.OpenSession(context.Background(), p.resource(), g)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close(context.Background()) })
	return s
}

func TestReadOnlySessionReadsButDoesNotWrite(t *testing.T) {
	repo := makeRepo(t)
	p := New(repo)
	s := openSession(t, p, CapRead, "", "l1")

	res, err := s.Invoke(context.Background(), core.Invocation{
		Capability: CapRead,
		Operation:  "read",
		Input:      json.RawMessage(`{"path":"README.md"}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	if string(res.Output) != "hello\n" {
		t.Fatalf("unexpected content: %q", res.Output)
	}

	_, err = s.Invoke(context.Background(), core.Invocation{
		Capability: CapWrite,
		Operation:  "write",
		Input:      json.RawMessage(`{"path":"x.txt","content":"x"}`),
	})
	if err == nil {
		t.Fatal("read-only session must refuse write")
	}
}

func TestMutatingSessionUsesIsolatedWorktree(t *testing.T) {
	repo := makeRepo(t)
	p := New(repo)
	s := openSession(t, p, CapWrite, "", "l2")

	gs := s.(*session)
	if gs.dir == repo {
		t.Fatal("mutating session must not use the base checkout")
	}
	if gs.branch == "" {
		t.Fatal("mutating session should have a branch")
	}
	if _, err := os.Stat(filepath.Join(gs.dir, "README.md")); err != nil {
		t.Fatalf("worktree not populated: %v", err)
	}

	// write in the worktree
	_, err := s.Invoke(context.Background(), core.Invocation{
		Capability: CapWrite,
		Operation:  "write",
		Input:      json.RawMessage(`{"path":"new.txt","content":"from worker\n"}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	// base checkout is untouched
	if _, err := os.Stat(filepath.Join(repo, "new.txt")); !os.IsNotExist(err) {
		t.Fatal("worker write leaked into base checkout")
	}
	// worktree has it
	if _, err := os.Stat(filepath.Join(gs.dir, "new.txt")); err != nil {
		t.Fatalf("write missing in worktree: %v", err)
	}
}

func TestWriteScopeEnforced(t *testing.T) {
	repo := makeRepo(t)
	p := New(repo)
	s := openSession(t, p, CapWrite, "pkg/auth", "l3")

	_, err := s.Invoke(context.Background(), core.Invocation{
		Capability: CapWrite,
		Operation:  "write",
		Input:      json.RawMessage(`{"path":"pkg/auth/login.go","content":"package auth"}`),
	})
	if err != nil {
		t.Fatalf("in-scope write failed: %v", err)
	}
	_, err = s.Invoke(context.Background(), core.Invocation{
		Capability: CapWrite,
		Operation:  "write",
		Input:      json.RawMessage(`{"path":"pkg/web/handler.go","content":"package web"}`),
	})
	if err == nil {
		t.Fatal("out-of-scope write must be denied")
	}
}

func TestPathTraversalDenied(t *testing.T) {
	repo := makeRepo(t)
	p := New(repo)
	s := openSession(t, p, CapWrite, "", "l4")

	cases := []string{"../escape.txt", "/etc/passwd", "a/../../escape.txt"}
	for _, path := range cases {
		_, err := s.Invoke(context.Background(), core.Invocation{
			Capability: CapWrite,
			Operation:  "write",
			Input:      json.RawMessage(`{"path":` + strconvQuote(path) + `,"content":"x"}`),
		})
		if err == nil {
			t.Fatalf("path %q should be denied", path)
		}
	}
}

func TestSessionRunsCommandInWorkspace(t *testing.T) {
	repo := makeRepo(t)
	p := New(repo)
	s := openSession(t, p, CapWrite, "", "l5")

	res, err := s.Invoke(context.Background(), core.Invocation{
		Capability: CapCommand,
		Operation:  "run",
		Input:      json.RawMessage(`{"argv":["git","rev-parse","--abbrev-ref","HEAD"]}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.ExitCode == nil || *res.ExitCode != 0 {
		t.Fatalf("command failed: %+v", res)
	}
	if got := strings.TrimSpace(string(res.Output)); !strings.HasPrefix(got, "multy/") {
		t.Fatalf("expected multy branch, got %q", got)
	}
}

func strconvQuote(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

var _ = core.ErrDenied
