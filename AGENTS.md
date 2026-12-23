# AGENTS.md

`rla` — a Really Light Agent. Go agent harness: daemon + thin frontends.

## Project thought

**Runtime overhead light as codex, context lean as pi.**
Every change is judged against these two: don't add runtime cost, don't add
context cost. ~500 tokens for a hello is the bar.

## Architecture

Backend/frontend are strictly separated:

- The **daemon** is the single source of truth: sessions, agent loop,
  permissions, config. Frontends never own the agent loop.
- **One session, many frontends**: any number of clients (TUI, Web UI, ACP
  clients) attach to the same session and see the live stream.
- **Frontend disconnect ≠ stop**: agents keep working in the daemon while
  frontends are gone; clients reconnect and resume where they left off.

## Protocol: ACP as decision offload

The external protocol is ACP (JSON-RPC 2.0 over WebSocket/stdio). Use ACP as
the decision offload: protocol semantics (prompt, cancel, resume, lifecycle,
permissions) follow the ACP spec — don't invent a second API, don't add REST
or SSE. Inside the runtime, use plain Go calls, no RPC.

## Reference

`DESIGN.md` is the authoritative design spec (Chinese, ~8K tokens). Don't read
it upfront — consult only the relevant section when making **architectural or
protocol-level decisions**. For normal code changes, this file is sufficient.

## Before finishing

Run `go test ./...`.

## Testing

- Prefer e2e: tests prove the built thing works (real binary/app/user flows), not that functions match expectations.
- Delete tests whose scope duplicates e2e or each other.
- Unit tests only for what e2e cannot reasonably cover (pure algorithms, edge parsing); state why.
- Expect total LOC to shrink when refactoring tests.
