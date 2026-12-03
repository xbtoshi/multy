# multy — Fork Plan & Architecture

Status: scaffolding. Date: 2026-12-04.

## 1. What we are building

A local, self-hosted, model-agnostic multi-agent system for **defensive** work:
audit and improve local projects, and drive local devices. Inspired by
[ARTEX](https://github.com/BaaRai/ARTEX) (autonomous pentesting) but retargeted
from online web targets to local code and devices.

Core properties (from `AGENTS.md`):

- **Planner + persistent blackboard + small stateless workers.** State lives
  outside the prompt (PostgreSQL graph), so every worker run starts fresh at
  ~10K-30K tokens instead of dragging 350K+ token histories.
- **Specialized read-only / verifier workers** (static-analysis runner,
  test/harness writer, diff verifier, Cyber Vault researcher), running
  sequentially or 2-wide against the local Spark gateway (`MAX_NUM_SEQS=2`).
- **Automatic checkpointing** for long unattended runs.

## 2. Foundation decision: fork ARTEX

We forked-and-audited ARTEX at commit `c03939c` (2026-12-03) with five parallel
read-only audits. Verdict: **fork the skeleton, leave the body.**

Why ARTEX and not greenfield on the Norma SDK:

- The blackboard/intent/evidence layer (`db/`, ~28K LOC) has **zero Norma
  imports** — it is the hard, valuable part, and rebuilding it costs more than
  the entire fork integration surface.
- The planner/worker loop (`server/engine.go`, `agent/planner.go`,
  `agent/worker.go`) is **target-agnostic**: an intent is "a row with an opaque
  summary and optional anchors" (`db/exploration.go:291-300`). Nothing in the
  scheduler requires the summary to be an HTTP attack.
- The context-rot problem is already solved and measured in production:
  per-worker input tokens p50 15K / p90 21.5K (`docs/context-telemetry.md`),
  with cold-digest compaction (`agent/coldgraph.go`, `agent/compaction.go`).

Licensing: ARTEX is **AGPL-3.0** (our fork stays AGPL, source published; fine
for self-hosted use). Norma SDK is Apache-2.0 (permissive, no constraints).

### 2.1 What we keep / replace / drop

| Keep (near-unchanged) | Replace (domain layer) | Drop / leave unwired |
|---|---|---|
| `server/engine.go` scheduler, leases, fencing | target parsing/seeding (`server/server.go:2095-2217`) | `traffic/` (13K LOC MITM) |
| `agent/planner.go`, `agent/worker.go` loop | asset graph → repo/file/symbol graph | `extension/` (Chrome capture) |
| `db/` graph, migrations, intent queue, archives | HTTP evidence → diff/log/screenshot evidence | `egress-guard/`, `enrich/` |
| `llmpool`, `llmrec`, `mcphttp` | prompts (`agent/planner.go:472-524`, `agent/worker.go:276-314`) | `sandbox/` (v0.1; revisit for fuzz) |
| `guard/` generic half, `knowledge/` loader | `prove_goal` HTTP proof → local verification | offensive skills (bbot-recon, edr-bypass-re, …) |
| tool catalog/assembly (`agent/assembly.go`) | `coverage_ledger` → code/device coverage | web domain pages in `web/` |
| transcript/resume, budgets, settlement | `report/` wording → code-audit reports | |

### 2.2 Database: PostgreSQL, final answer

**Keep PostgreSQL.** A SQLite port is 3-6 engineer-months (JSONB operators,
advisory locks, plpgsql triggers, GIN/GiST, CIDR, array columns, row-level
locks, archive format) versus days to bundle Postgres 16 in Compose. We also
need MVCC for concurrent workers. SQLite stays only where it already lives
(traffic index, which we drop anyway).

## 3. Core architecture

```
Goal (operator)
   │
   ▼
Planner ── defines acceptance criteria, decomposes into intents
   │
   ▼
Intent queue (PostgreSQL, leased + fenced)  ◄── blackboard: facts, findings,
   │                                            file maps, hypotheses, digests
   ▼
Orchestrator: resource leases · capability policy · scheduling · integration
   │
   ▼
Capability router ── built-in plugin | subprocess plugin | MCP-backed plugin
   │
   ├─ git-workspace   (repo worktrees, path-scope leases)
   ├─ device-android / device-ios / device-desktop   (later)
   ├─ browser         (later)
   └─ cyber-vault     (HTTP MCP, zero code changes)
   │
   ▼
Verifier (on demand) ── clean worktree, structured verdict, gates merge
```

### 3.1 Roles: Planner + Worker + on-demand Verifier

- **Planner** — decides what and why. Defines "done" (acceptance criteria) for
  every goal. Does **not** certify its own completion.
- **Worker** — executes one intent in an isolated workspace. May self-test for
  fast feedback, but its "tests pass" is not final verification.
- **Verifier** — new role (ARTEX has none). Fresh context, clean worktree,
  receives goal + acceptance criteria + candidate artifact, **not** the
  worker's transcript. Returns `pass | fail | inconclusive` + evidence.
  Implemented as a worker profile (prompt + restricted permissions + verdict
  contract), not a new daemon. Deterministic checks (build/test/lint) need no
  LLM; the LLM verifier is for reproducing bugs, interpreting failures, and
  judging evidence.

**The orchestrator enforces the gate**: a mutating intent cannot merge or count
as complete until required verification passes.

### 3.2 Concurrency model

- Spark gateway has `MAX_NUM_SEQS=2`. ARTEX has **no in-flight LLM cap** (only
  rate limits + coarse per-task worker count). Add one shared semaphore
  decorator around the physical `llm.Provider` (same pattern as `llmrec` /
  `llmpool`), sized by config. It must wrap the physical provider because
  retries/failover multiply logical calls.
- `workers=2`, one running task for a hard cap.
- LLM slots are separate from tool concurrency: 2 LLM streams does not mean
  only 2 tool operations. Repo/device leases govern that.

### 3.3 Resource leases & conflict avoidance

Extend the intent claim/fence machinery (`db/exploration.go:1403-1497`) into
resource leases. Conflict avoidance is a **scheduling rule**, not a prompt
instruction:

- `exclusive` — one writer/session (physical device, benchmark rig)
- `shared-read` — many readers, one writer (repo snapshot for read-only work)
- `capacity:N` — N concurrent consumers
- `measurement-isolated` — no competing benchmark/profiling jobs

Software targets:

1. Never modify the user's checkout. Start from an explicit commit; report a
   dirty tree, never stash it.
2. Read-only workers share a snapshot. Each **writing** intent gets its own
   `git worktree` + branch.
3. The planner assigns an ownership scope (path/module prefixes). Overlapping
   write scopes serialize.
4. One integrator merges branches into the run branch, running tests after
   each merge. Conflicts or stale bases → stop and replan, never auto-resolve
   semantic conflicts.
5. Optimization requires a measurable fitness function: baseline benchmark
   first, accept only if correctness holds and the metric improves beyond the
   noise threshold.

Device targets:

- One mutating session per physical device (UI state carries across actions).
  Read-only log/metric collection may be shared where the driver supports it.

## 4. Plugin / MCP model

**Plugins architecturally; MCP as one transport.** The core knows only
resources, capabilities, leases, artifacts, and verification.

Stable contracts (Go interfaces in `core/`):

- `ResourceProvider` — "what exists?" (repo, phone, browser, VM, DB, …)
- `CapabilityProvider` — "what can be done?" (fs.read, device.ui, …)
- `Session`/`Driver` — invoke operations, observe, collect artifacts, close
- `Verifier` — does the artifact satisfy the acceptance criteria?
- `EvidenceSink` / `PolicyHook` — uniform artifact envelope
  (`{ID, Kind, URI, SHA256, Producer, Resource, Metadata}`) and core-owned
  authorization on every privileged operation

Rules:

- Plugins describe capabilities. **The orchestrator owns authority.** MCP is a
  transport, not a security boundary.
- MCP tool names `mcp__<server>__<tool>`; ARTEX's per-run MCP lifecycle
  (`server/assembly.go`, `agent/assembly.go`) is the adapter host.
- Cyber Vault is an HTTP MCP on the LAN; no code change. (If loopback:
  `ARTEX_MCP_ALLOW_LOCAL=1`; stdio MCP requires `ARTEX_SANDBOX=off`, so prefer
  HTTP transport.)
- The core must never change to add an iOS driver or a Rust verifier. Prove
  this early with a **dummy second plugin** (mock phone / local HTTP service):
  if it forces scheduler changes, the abstraction is wrong.

## 5. Evidence model (replace HTTP proof)

Steal ARTEX's discipline, re-key the content:

- Facts get `source` + `confidence` + server-computed `provenance`; a quote
  must appear verbatim in recorded tool output or the fact is downgraded
  (`agent/tools.go:2012-2104`). Keep this.
- Findings bind to **content-addressed, hash-verified artifacts** (fsync,
  atomic rename, re-hash on read — `evidence/store.go`) — but the artifacts
  are diffs, test logs, sanitizer output, screenshots, UI trees, and device
  logs, not HTTP exchanges.
- `prove_goal` accepts local proofs: repo/commit, file:line span, snippet,
  data-flow trace, command + exit code, artifact hashes, verifier verdict.
- `coverage_ledger` becomes `(module/surface/device-scenario, risk_area,
  outcome, evidence)`. "No row = unexamined, never clean."

## 6. v0.1 scope

**Milestone: one local static-analysis worker end-to-end.**

Completed:

1. ~~Fork `BaaRai/ARTEX` on GitHub; clone into this repo (keep `AGENTS.md`).~~
   -> `github.com/xbtoshi/multy`, upstream remote tracked.
2. ~~`core/` — target-agnostic kernel: Resource, Capability, Policy, Lease
   (exclusive/shared-read/capacity/measurement-isolated), Session, Router,
   Verifier, FileSink (content-addressed evidence), MCP adapter, Registry.~~
3. ~~`plugins/gitworkspace` — repo resource, worktree-per-mutating-session,
   path-scope enforcement, traversal/absolute-path refusal, command runner.~~
4. ~~`plugins/mockphone` — dummy second target, proving the seam.~~
5. ~~`llmcap` — in-flight semaphore decorator for Spark's `MAX_NUM_SEQS=2`
   (holds permits for full stream lifetime, ctx-aware, Complete covered).~~
6. ~~Integration tests: two target kinds through one router, lease conflicts,
   approval gate leaves no lease, fence/expiry.~~
7. ~~Wire `llmcap.WrapShared` into both provider paths
   (`providerForProfile`, `applyLLM`), env-gated by
   `ARTEX_LLM_MAX_INFLIGHT`; one process-wide semaphore shared across
   profiles.~~
8. ~~Engine orchestrator seam: `IntentOrchestrator` hook in `runIntent`
   (begin after claim, finish after settlement, workspace override via
   `agent.WithWorkDir`), nil-safe.~~
9. ~~`orchestrator/` composition package (assign/release/verify/gate/evidence).~~
10. ~~Rust local runner (`runner/`, `docs/RUNNER-PROTOCOL.md`): protocol,
    Unix-socket server, driver trait, local-workspace driver, session
    lifecycle; Go `runnerclient` (client + core.Plugin adapter + e2e tests
    over a real socket). Same WebUI; Go control plane; Rust runner.~~

Remaining:

11. Headless core wiring: planner + blackboard + llmpool + engine, Postgres in
    Compose. `ARTEX_SANDBOX=off`, `-proxy ""`, no browser/traffic wiring.
12. New graph nodes: file-map (path/symbol/content-hash), test-run results;
    persist `Planner.todos` (currently RAM-only, `agent/planner.go:53-60`).
13. Wire `core.Verifier` into the engine settlement path (local evidence
    artifacts + `pass/fail/inconclusive` gate).
14. Cyber Vault wired as HTTP MCP; one static-analysis custom tool (e.g.
    semgrep/gosec) to prove the tool path.
15. Run against a deliberately vulnerable test repo; report file:line findings
    with verified evidence.
16. macOS runner driver (Accessibility/UI automation), Android/ADB driver —
    after the control-plane loop works end-to-end.
9. New graph nodes: file-map (path/symbol/content-hash), test-run results;
   persist `Planner.todos` (currently RAM-only, `agent/planner.go:53-60`).
10. Local evidence artifacts + verifier role with `pass/fail/inconclusive`
    (wire `core.Verifier` into the engine's settlement path).
11. Cyber Vault wired as HTTP MCP; one static-analysis custom tool (e.g.
    semgrep/gosec) to prove the tool path.
12. Run against a deliberately vulnerable test repo; report file:line findings
    with verified evidence.

**Explicitly out of v0.1:** device plugins, web UI rewrite (use API/headless),
sandbox runner, fuzz harness, multi-task concurrency, Norma-level changes.

## 7. Open questions

1. Device first: Android, iOS, or desktop? (iOS MCP exists; Android/ADB is
   simplest to start.)
2. "Optimize" for a software target: performance, code quality, security, or
   all three? Determines the verifier fitness functions.
3. Keep ARTEX's Next.js UI long-term (rewrite domain pages) or stay
   headless/API-first?

## Appendix: audit artifacts

Full read-only audits (agent loop, persistence, LLM/worker model, package
classification, DB portability) were run against
`/Users/anton/.cache/tmp/opencode/artex-audit`. Key numbers:

- ARTEX: 126.9K Go LOC + 68.5K TS/TSX; 74 tables; ~25-35% cleanly reusable.
- `server/` (42.6K) and `agent/` (19.3K) are the fork surface.
- Worker context telemetry: p50 15K / p90 21.5K tokens (the AGENTS.md target).
- SQLite port: 3-6 engineer-months. Rejected.
