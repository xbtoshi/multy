package runnerclient

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/Autumn-27/artex/core"
)

// startRunner builds (once) and launches the Rust runner in a temp dir, then
// returns the socket path. Skipped when cargo/rust is unavailable or when
// MULTY_SKIP_RUNNER_E2E=1.
func startRunner(t *testing.T) (string, string) {
	t.Helper()
	if os.Getenv("MULTY_SKIP_RUNNER_E2E") == "1" {
		t.Skip("MULTY_SKIP_RUNNER_E2E=1")
	}
	if _, err := exec.LookPath("cargo"); err != nil {
		t.Skip("cargo not available")
	}
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "hello.txt"), []byte("from runner"), 0o644); err != nil {
		t.Fatal(err)
	}
	sock := filepath.Join(t.TempDir(), "runner.sock")
	bin := filepath.Join(t.TempDir(), "multy-runner")

	build := exec.Command("cargo", "build", "--offline", "--quiet")
	build.Dir = "../runner"
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("cargo build: %v: %s", err, out)
	}
	// copy the built binary (cargo output is shared)
	src := filepath.Join("..", "runner", "target", "debug", "multy-runner")
	data, err := os.ReadFile(src)
	if err != nil {
		t.Fatalf("read runner binary: %v", err)
	}
	if err := os.WriteFile(bin, data, 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bin, "runner", "--socket", sock, "--root", root)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatalf("start runner: %v", err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_, _ = cmd.Process.Wait()
	})
	for i := 0; i < 200; i++ {
		if _, err := os.Stat(sock); err == nil {
			return sock, root
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("runner socket did not appear")
	return "", ""
}

func TestRunnerEndToEnd(t *testing.T) {
	sock, _ := startRunner(t)
	ctx := context.Background()
	c, err := Dial(sock)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	info, err := c.Info(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if info.Protocol != 0 || len(info.Drivers) == 0 {
		t.Fatalf("unexpected info: %+v", info)
	}
	resources, err := c.Resources(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(resources) == 0 || resources[0].Kind != "local-workspace" {
		t.Fatalf("unexpected resources: %+v", resources)
	}

	sess, err := c.OpenSession(ctx, resources[0], "fs.read", "lease_1", 1)
	if err != nil {
		t.Fatal(err)
	}
	res, err := sess.Invoke(ctx, core.Invocation{
		Capability: "fs.read",
		Operation:  "read",
		Input:      json.RawMessage(`{"path":"hello.txt"}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	if string(res.Output) == "" {
		t.Fatal("empty read output")
	}
	var out struct {
		Content string `json:"content"`
	}
	if err := json.Unmarshal(res.Output, &out); err != nil {
		t.Fatal(err)
	}
	if out.Content != "from runner" {
		t.Fatalf("content = %q", out.Content)
	}
	obs, err := sess.Observe(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if obs.Kind != "local-workspace" {
		t.Fatalf("observation kind = %q", obs.Kind)
	}
	if err := sess.Close(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestRunnerRejectsTraversal(t *testing.T) {
	sock, _ := startRunner(t)
	ctx := context.Background()
	c, err := Dial(sock)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	resources, _ := c.Resources(ctx)
	sess, err := c.OpenSession(ctx, resources[0], "fs.write", "lease_1", 1)
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close(ctx)
	_, err = sess.Invoke(ctx, core.Invocation{
		Capability: "fs.write",
		Operation:  "write",
		Input:      json.RawMessage(`{"path":"../escape","content":"x"}`),
	})
	if err == nil {
		t.Fatal("runner should reject traversal")
	}
}
