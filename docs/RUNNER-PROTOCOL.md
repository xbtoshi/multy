# multy runner protocol (v0)

Status: draft. Date: 2026-12-04.

The runner is a small local process that owns device access. The Go control
plane connects **out** to it; the runner never listens on a public interface.
The same binary is `multy runner` in Rust and, later, embeddable in the Go
server.

## Transport

- Length-prefixed JSON frames over a Unix domain socket (macOS/Linux) or
  named pipe (Windows), path `~/.multy/runner.sock` (override
  `MULTY_RUNNER_SOCKET`).
- One connection = one session. Frames are
  `{ "v": 0, "id": "<req>", "method": "...", "params": {...} }` and
  `{ "v": 0, "id": "<req>", "result": {...} }` or
  `{ "v": 0, "id": "<req>", "error": { "code": "...", "message": "..." } }`.
- Server-initiated events use `"id": "-"` and `"event": "..."`.
- Every request carries the control plane's lease/fence:
  `"auth": { "lease_id": "...", "fence": 123 }`.

## Methods (v0)

| method | purpose |
|---|---|
| `runner.info` | version, host, platform, capabilities, permission status |
| `resource.list` | devices/repos visible to the runner |
| `resource.get` | one resource + permission metadata |
| `session.open` | `{resource, capability, lease_id, fence}` → `{session_id}` |
| `session.invoke` | `{session_id, capability, operation, input, idempotency_key}` → result |
| `session.observe` | `{session_id}` → observation + artifact refs |
| `session.close` | `{session_id}` |
| `permission.request` | ask the runner to trigger the OS permission flow |

## Errors

`not_found`, `permission_denied`, `permission_required`, `lease_conflict`,
`stale_fence`, `unsupported`, `busy`, `internal`.

`permission_required` is a normal state: it names the OS permission the
operator must grant (e.g. `macos.accessibility`, `android.adb`,
`ios.developer-mode`). It is never an instruction to bypass anything.

## Capabilities

- `device.observe` — screenshot, UI tree, logs (shared-read)
- `device.ui` — tap/type/launch (exclusive)
- `device.install` — install/uninstall app (privileged)
- `device.shell` — shell on device (privileged, off by default)
- `fs.read` / `fs.write` / `command.run` — local workspace
- `benchmark.run` — measurement-isolated

## Non-goals

The runner does not decide policy, merge code, judge findings, or store the
blackboard. It reports facts and artifacts; the Go control plane owns
authority, verification and evidence.
