package agent

import "context"

// workDirOverrideKey carries a per-run workspace chosen by the server's
// orchestrator (e.g. an isolated git worktree). Empty/unset keeps the
// historical per-intent run directory under workDir.
type workDirOverrideKey struct{}

// WithWorkDir returns a context that pins the worker's run directory to dir.
// The directory is used as-is (the caller is responsible for creating and
// isolating it); the agent never creates or removes it.
func WithWorkDir(ctx context.Context, dir string) context.Context {
	if dir == "" {
		return ctx
	}
	return context.WithValue(ctx, workDirOverrideKey{}, dir)
}

// workDirOverride returns the pinned directory, if any.
func workDirOverride(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	dir, _ := ctx.Value(workDirOverrideKey{}).(string)
	return dir
}

// envOverrideKey carries extra environment for commands run in the
// orchestrator-provided workspace.
type envOverrideKey struct{}

// WithWorkEnv attaches extra environment (KEY=VALUE) for the worker's shell
// commands in the overridden workspace.
func WithWorkEnv(ctx context.Context, env []string) context.Context {
	if len(env) == 0 {
		return ctx
	}
	return context.WithValue(ctx, envOverrideKey{}, append([]string(nil), env...))
}

func workEnv(ctx context.Context) []string {
	if ctx == nil {
		return nil
	}
	env, _ := ctx.Value(envOverrideKey{}).([]string)
	return env
}

// WorkDirOverride exposes the orchestrator-pinned work directory for the
// server's integration tests. It is read-only.
func WorkDirOverride(ctx context.Context) string { return workDirOverride(ctx) }
