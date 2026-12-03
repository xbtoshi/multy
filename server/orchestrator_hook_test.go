package server

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/Autumn-27/artex/agent"
	"github.com/Autumn-27/artex/db"
)

type fakeIntentOrch struct {
	beginCalls int
	endCalls   int
	lastTask   string
	lastIntent int64
	lastSumm   string
	lastVerd   string
	session    IntentSession
	releaseErr error
	beginErr   error
}

func (f *fakeIntentOrch) BeginIntent(_ context.Context, taskID string, intentID int64, summary string) (IntentSession, func(context.Context) error, error) {
	f.beginCalls++
	f.lastTask = taskID
	f.lastIntent = intentID
	f.lastSumm = summary
	if f.beginErr != nil {
		return nil, nil, f.beginErr
	}
	return f.session, func(context.Context) error { return f.releaseErr }, nil
}

func (f *fakeIntentOrch) EndIntent(_ context.Context, _ string, _ int64, verdict string) error {
	f.endCalls++
	f.lastVerd = verdict
	return nil
}

type fakeSession struct {
	dir string
	env []string
}

func (s fakeSession) Dir() string   { return s.dir }
func (s fakeSession) Env() []string { return s.env }

func testIntent(id int64, summary string) *db.Node {
	payload, _ := json.Marshal(map[string]any{"summary": summary})
	return &db.Node{ID: id, Kind: "intent", Payload: payload}
}

func TestBeginIntentOrchestrationNilIsNoop(t *testing.T) {
	e := &Engine{}
	ctx := context.Background()
	got, finish := e.beginIntentOrchestration(ctx, "7", testIntent(1, "x"), "w")
	if got != ctx {
		t.Fatal("nil orchestrator must return the same context")
	}
	finish("done") // must not panic
}

func TestBeginIntentOrchestrationInjectsWorkspace(t *testing.T) {
	fake := &fakeIntentOrch{session: fakeSession{dir: "/tmp/worktree", env: []string{"FOO=bar"}}}
	e := &Engine{}
	e.SetEngineOrchestrator(fake)
	ctx := context.Background()

	got, finish := e.beginIntentOrchestration(ctx, "7", testIntent(42, "audit auth"), "w")
	if fake.beginCalls != 1 || fake.lastTask != "7" || fake.lastIntent != 42 || fake.lastSumm != "audit auth" {
		t.Fatalf("bad begin call: %+v", fake)
	}
	// The override must be visible through the agent package's helpers.
	if dir := agentWorkDirFrom(got); dir != "/tmp/worktree" {
		t.Fatalf("work dir override not applied: %q", dir)
	}
	finish("done")
	if fake.endCalls != 1 || fake.lastVerd != "done" {
		t.Fatalf("end not called with verdict: %+v", fake)
	}
	finish("done") // idempotent
	if fake.endCalls != 1 {
		t.Fatal("finish must be idempotent")
	}
}

func TestBeginIntentOrchestrationFallsBackOnError(t *testing.T) {
	fake := &fakeIntentOrch{beginErr: context.DeadlineExceeded}
	e := &Engine{}
	e.SetEngineOrchestrator(fake)
	ctx := context.Background()

	got, finish := e.beginIntentOrchestration(ctx, "7", testIntent(1, "x"), "w")
	if got != ctx {
		t.Fatal("failed begin should return original context")
	}
	finish("done") // must not panic; EndIntent must not be called
	if fake.endCalls != 0 {
		t.Fatal("failed begin must not call EndIntent")
	}
}

// agentWorkDirFrom mirrors what the agent package reads from the context.
func agentWorkDirFrom(ctx context.Context) string {
	return agentWorkDirFromCtx(ctx)
}
func agentWorkDirFromCtx(ctx context.Context) string {
	return agent.WorkDirOverride(ctx)
}
