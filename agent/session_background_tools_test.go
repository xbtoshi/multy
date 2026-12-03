package agent

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Autumn-27/artex/db"
	"github.com/Autumn-27/artex/sandbox"
	"github.com/Autumn-27/norma/agentcore"
)

// Norma's background-task tools run commands in the panel process, outside
// the sandbox. While the sandbox is required, no production session may offer
// them to the model.
var backgroundTaskTools = []string{"Monitor", "TaskOutput", "TaskStop", "TaskList"}

// requireSandboxForTest puts the process in ARTEX_SANDBOX=required mode, with
// no tool augmentation or catalogue, for the duration of the test.
func requireSandboxForTest(t *testing.T) {
	t.Helper()
	t.Setenv("ARTEX_SANDBOX", sandbox.ModeRequired)
	t.Setenv("AGENT_CORE_DISABLE_BACKGROUND_TASKS", "")
	oldEx, oldAug, oldRes := CurrentSandboxExecutor(), ToolAugment(), ToolResolve()
	t.Cleanup(func() {
		SetSandboxExecutor(oldEx)
		SetToolAugment(oldAug)
		SetToolResolve(oldRes)
	})
	SetSandboxExecutor(&SandboxExecutor{Mode: sandbox.ModeRequired})
	SetToolAugment(nil)
	SetToolResolve(nil)
	if !SandboxRequired() {
		t.Fatal("sandbox is not in required mode")
	}
}

// offeredTools returns the tool names of the first model request, failing the
// test when the session never called the model.
func offeredTools(t *testing.T, p *captureToolNamesProvider) map[string]bool {
	t.Helper()
	p.mu.Lock()
	called := p.names != nil
	p.mu.Unlock()
	if !called {
		t.Fatal("the session never sent a model request")
	}
	return p.seen()
}

func assertNoBackgroundTaskTools(t *testing.T, p *captureToolNamesProvider) {
	t.Helper()
	got := offeredTools(t, p)
	for _, name := range backgroundTaskTools {
		if got[name] {
			t.Errorf("model was offered %s (offered: %v)", name, got)
		}
	}
}

func TestProductionSessionsOfferNoBackgroundTaskTools(t *testing.T) {
	requireSandboxForTest(t)
	workDir := t.TempDir()

	t.Run("chat execution agent", func(t *testing.T) {
		prov := &captureToolNamesProvider{}
		c := NewChatAgent(prov, "test-model", workDir, nil, 100000)
		if _, err := c.Chat(t.Context(), "pentest", "conv-bgtools-pentest", "hello", 1, 0, false, nil); err != nil {
			t.Fatal(err)
		}
		assertNoBackgroundTaskTools(t, prov)
	})

	// Auto's base list is nil. Norma reads a nil list as "install my own
	// unconfined file and shell tools", so none of those may appear either.
	t.Run("chat orchestration agent", func(t *testing.T) {
		prov := &captureToolNamesProvider{}
		c := NewChatAgent(prov, "test-model", workDir, nil, 100000)
		if _, err := c.Chat(t.Context(), "auto", "conv-bgtools-auto", "hello", 1, 0, false, nil); err != nil {
			t.Fatal(err)
		}
		assertNoBackgroundTaskTools(t, prov)
		got := prov.seen()
		for _, name := range []string{"Bash", "Read", "Write", "Edit", "MultiEdit", "LS", "Glob", "Grep"} {
			if got[name] {
				t.Errorf("auto was offered Norma's default tool %s", name)
			}
		}
	})

	t.Run("goal decomposition", func(t *testing.T) {
		prov := &captureToolNamesProvider{}
		// The fixture answers in plain text, so the decomposer reports a contract
		// error. Only the offered tools matter here.
		_, _ = DecomposeGoals(t.Context(), prov, t.TempDir(), "Audit auth on lab.local", "", nil, guardTaskStore(t), 0, nil)
		assertNoBackgroundTaskTools(t, prov)
	})

	t.Run("planner", func(t *testing.T) {
		d := testDB(t)
		t.Cleanup(func() { _ = d.Close() })
		task, err := d.CreateTaskWithOptions("", "", db.TaskCreateOptions{})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = d.DeleteTask(task.ID) })
		ts := d.Exploration(task.ExplorationID)
		if _, err := ts.AddNode(db.KindGoal, map[string]any{"text": "Audit /admin"}, 0, "open", "goals", nil); err != nil {
			t.Fatal(err)
		}
		if _, err := ts.AddIntent(map[string]any{"summary": "Audit the fixture admin endpoint"}, 0, nil, "fixture"); err != nil {
			t.Fatal(err)
		}
		prov := &captureToolNamesProvider{}
		p := NewPlanner(prov, "test-model", workDir, nil, 0, 2)
		_, _, _ = p.Plan(t.Context(), task.ID, nil, ts, "", nil, nil, nil)
		assertNoBackgroundTaskTools(t, prov)
	})

	t.Run("main agent", func(t *testing.T) {
		d := testDB(t)
		t.Cleanup(func() { _ = d.Close() })
		expID, err := d.CreateExploration("bgtools main agent", "no background-task tools")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _, _ = d.Exec(`DELETE FROM explorations WHERE id=$1`, expID) })
		prov := &captureToolNamesProvider{}
		m := NewMainAgent(prov, "test-model", workDir, nil, 0, 1)
		if _, err := m.Chat(t.Context(), expID, 0, nil, d.Exploration(expID), "verify goal", "status?", nil, nil, nil, nil, nil, nil); err != nil {
			t.Fatal(err)
		}
		assertNoBackgroundTaskTools(t, prov)
	})

	t.Run("worker", func(t *testing.T) {
		d := testDB(t)
		t.Cleanup(func() { _ = d.Close() })
		expID, err := d.CreateExploration("bgtools worker", "no background-task tools")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _, _ = d.Exec(`DELETE FROM explorations WHERE id=$1`, expID) })
		es := d.Exploration(expID)
		payload := map[string]any{"summary": "probe"}
		intentID, err := es.AddNode("intent", payload, 0, "running", "planner", nil)
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := json.Marshal(payload)
		prov := &captureToolNamesProvider{}
		w := NewWorker(prov, "test-model", workDir, nil, 0, 1)
		if _, _, err := w.Execute(t.Context(), "work#1", expID, nil, es, &db.Node{ID: intentID, Payload: raw}, nil, nil, nil, nil); err != nil {
			t.Fatal(err)
		}
		assertNoBackgroundTaskTools(t, prov)
	})

	// captureRun is the constructor the planner uses. Check it on its own too,
	// with a nil tool list: Norma reads nil as "install my own unconfined file
	// and shell tools", so the model must be offered no tools at all.
	t.Run("captureRun", func(t *testing.T) {
		prov := &captureToolNamesProvider{}
		if _, _, err := captureRun(t.Context(), agentcore.Options{Provider: prov, MaxTurns: 1}, "hello", nil); err != nil {
			t.Fatal(err)
		}
		if got := offeredTools(t, prov); len(got) != 0 {
			t.Fatalf("nil tool list offered %v, want no tools", got)
		}
	})
}

// TestNoDirectNormaSessions keeps every session behind newSession: a direct
// agentcore.NewSession call would bring the background-task tools back.
func TestNoDirectNormaSessions(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") || f == "session.go" {
			continue
		}
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(src), "agentcore.NewSession(") {
			t.Errorf("%s calls agentcore.NewSession directly; use newSession", f)
		}
	}
}
