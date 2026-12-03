package server

import (
	"context"
	"encoding/json"
	"log"

	"github.com/Autumn-27/artex/agent"
	"github.com/Autumn-27/artex/db"
)

// IntentOrchestrator is the narrow seam between the ARTEX engine and multy's
// scheduling layer. The engine calls BeginIntent after a worker claims an
// intent and EndIntent after settlement; the implementation may allocate an
// isolated workspace (worktree/device session), bind evidence, and release it.
//
// A nil orchestrator means stock ARTEX behavior: the worker uses its plain
// per-intent run directory. This keeps the fork's hot path unchanged until
// local-target orchestration is enabled.
type IntentOrchestrator interface {
	// BeginIntent is called after a worker claims an intent and before it
	// executes. It returns an optional session the worker may use, plus a
	// release func the engine must call on every exit path.
	BeginIntent(ctx context.Context, taskID string, intentID int64, summary string) (IntentSession, func(context.Context) error, error)
	// EndIntent is called after the intent settles. verdict is the engine's
	// terminal state (done/blocked/exhausted/stopped/...).
	EndIntent(ctx context.Context, taskID string, intentID int64, verdict string) error
}

// IntentSession is the optional workspace an IntentOrchestrator hands back.
// It is intentionally minimal: the worker only needs a directory and env to
// run tools. The richer session/lease machinery stays on the orchestrator
// side of the seam.
type IntentSession interface {
	// Dir is the workspace directory the worker should run in.
	Dir() string
	// Env is extra environment for commands spawned in the workspace.
	Env() []string
}

// EngineOrchestrator returns the engine's orchestrator; nil when disabled.
func (e *Engine) EngineOrchestrator() IntentOrchestrator { return e.orch }

// SetEngineOrchestrator installs (or clears) the engine orchestrator.
func (e *Engine) SetEngineOrchestrator(o IntentOrchestrator) { e.orch = o }

// intentSummary extracts the human-readable summary from an intent payload.
func intentSummary(intent *db.Node) string {
	if intent == nil || len(intent.Payload) == 0 {
		return ""
	}
	var p struct {
		Summary string `json:"summary"`
	}
	if json.Unmarshal(intent.Payload, &p) != nil {
		return ""
	}
	return p.Summary
}

// beginIntentOrchestration runs the orchestrator's BeginIntent for one intent.
// It returns a context carrying any workspace override, and a finish func that
// takes the terminal verdict. With no orchestrator configured both are no-ops.
//
// finish is idempotent and must be called exactly once on every exit path.
func (e *Engine) beginIntentOrchestration(ctx context.Context, taskID string, intent *db.Node, name string) (context.Context, func(verdict string)) {
	if e.orch == nil {
		return ctx, func(string) {}
	}
	session, release, err := e.orch.BeginIntent(ctx, taskID, intent.ID, intentSummary(intent))
	if err != nil {
		// Orchestration is an optimization, not a correctness gate: record
		// and fall back to the plain run directory rather than losing work.
		log.Printf("[%s] orchestrator begin failed for intent #%d: %v (using plain run dir)", name, intent.ID, err)
		return ctx, func(string) {}
	}
	if release == nil {
		release = func(context.Context) error { return nil }
	}
	if session != nil {
		if dir := session.Dir(); dir != "" {
			ctx = agent.WithWorkDir(ctx, dir)
		}
		if env := session.Env(); len(env) > 0 {
			ctx = agent.WithWorkEnv(ctx, env)
		}
	}
	done := false
	return ctx, func(verdict string) {
		if done {
			return
		}
		done = true
		if err := release(context.Background()); err != nil {
			log.Printf("[%s] orchestrator release failed for intent #%d: %v", name, intent.ID, err)
		}
		if err := e.orch.EndIntent(context.Background(), taskID, intent.ID, verdict); err != nil {
			log.Printf("[%s] orchestrator end failed for intent #%d: %v", name, intent.ID, err)
		}
	}
}
