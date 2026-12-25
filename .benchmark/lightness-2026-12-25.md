# Lightness Benchmark: 20 Idle Frontends & "hello" Tokens (Linux)

Measured **2026-12-23 to 2026-12-25** on a single Linux machine, comparing default-vs-default configurations across terminal coding agents.

> These are idle/startup figures on one machine, not a fixed ratio across all environments. Active sessions, loaded context, extensions, and tool execution grow memory and token usage for every agent.

## Summary

| Agent | 20 Idle Frontends (PSS) | vs `rla` | "hello" Tokens (`o200k_base`) | vs `rla` | Idle CPU (10s) | Architecture |
| --- | ---: | ---: | ---: | ---: | ---: | --- |
| **Claude Code** `2.1.318` | 2,624 MiB | 8.1x | 18,465 | 24.5x | 3.0% | One full process per window, no shared backend |
| **opencode** `v2.4.3` | 2,234 MiB | 6.9x | 7,485 | 9.9x | 7.6% | 20 TUIs + shared background server (285.7 MiB) |
| **pi** `1.7.0` | 1,394 MiB | 4.3x | 1,274 | 1.7x | 0.0% | One full process per window, no shared backend |
| **Codex** `0.179.0` | 1,376 MiB (range 1,372–1,380) | 4.3x | 6,667 | 8.8x | — | Default shared app-server + heavy frontends |
| **Crush** `v0.104.0` | 727 MiB (range 726–728) | 2.3x | not measured | — | 9.6% | Default one full process per window |
| **rla** `v0.4.0` | 322 MiB (avg of 318.3 / 326.3) | 1x | 755 | 1x | 0.0% | One shared daemon (~26 MiB) + thin frontends (13–17 MiB each) |
| **jcode** `v1.11.7` | 239 MiB | 0.74x | not directly comparable (671 core prompt only, excl. tools) | — | — | One shared daemon + thin frontends |

## Methodology

### Memory & Idle CPU (20 idle frontends)

- **Environment**: 20 interactive TUI frontends launched inside `120x40` pseudo-terminals (PTYs) in an empty working directory, spaced `0.12s` apart.
- **Settling & sampling**: Allowed `60s` to settle at the main input screen (no conversation history, no tools running), then sampled and sampled again `10s` later.
- **Memory metric**: **PSS** (Proportional Set Size — shared memory pages apportioned equally among sharing processes, approximating real physical RAM attributable to the application) read from `/proc/<pid>/smaps_rollup`. Totals include all backend/daemon processes and exclude the terminal emulator itself.
- **CPU metric**: Single-core CPU percentage averaged over the `10s` window (`100%` = one fully utilized logical core).
- **Isolation**: Isolated `HOME` / state directories and fake provider/API keys pointing at a local dead/fake endpoint; no real model calls were made.

### "hello" Request Tokens

- **Capture**: Typed `hello` in the real TUI and intercepted the actual outgoing HTTP request sent to a local fake endpoint.
- **Counting**: Counted system prompt + tool definitions + messages using `tiktoken` `o200k_base`. Note that `o200k_base` is not Claude's own tokenizer; it is used as a uniform yardstick across all agents.

#### Token Breakdowns

- **Claude Code (`2.1.318`) — 18,465 tokens**: system `1,738` + tools `14,053` (14 tools) + messages `2,674` (including environment injection).
- **opencode (`v2.4.3`) — 7,485 tokens**.
- **Codex (`0.179.0`) — 6,667 tokens**: includes `939` tokens of skills injection partly from the tester's own skills directory, so a completely clean machine would measure somewhat lower.
- **pi (`1.7.0`) — 1,274 tokens**: system `559` + tools `714` + message `1`.
- **rla (`v0.4.0`) — 755 tokens** (measured 2026-12-23): system `0` + tools `754` + message `1`.
- **jcode (`v1.11.7`) — not directly comparable**: core prompt only is `671` tokens, excluding tool definitions.
- **Crush (`v0.104.0`)**: hello tokens not measured.

## Caveats & Per-Agent Notes

- **Claude Code**: Measured in API-key mode (`auto` mode, default model `claude-opus-5-5`). Subscription-login tool sets may differ. Deferred tools were not loaded; loading them would only increase token count.
- **opencode**: Tested `v2.4.3` as installed (update prompt to `v2.6.7` left as default behavior). Memory includes its shared background server (`285.7 MiB`).
- **pi**: Measured with an isolated agent directory and no extensions; real setups with extensions will use more memory and tokens.
- **Codex**: Default configuration uses a shared app-server, but each frontend remains heavy. As noted above, the `6,667` hello token count includes `939` tokens from skills injection partly sourced from the tester's own skills directory.
- **Crush**: Measured in default per-window mode, not its optional server mode. Idle CPU (`9.6%`) is from its own run.
- **rla**: The `322 MiB` figure is the average of two isolated runs (`318.3 MiB` and `326.3 MiB`) with no provider configured. A separate run using the tester's real configuration measured `287.3 MiB`, giving an observed range of roughly `287–326 MiB` across configs; `322 MiB` is reported as the conservative isolated-config figure.
- **jcode**: Uses the same shared-daemon + thin-frontend architecture and measured lighter than `rla` (`239 MiB`, `0.74x`). Its semantic-memory embedding feature is reported to add roughly `140 MB` when enabled (published figures often disable it or list it separately); `239 MiB` is the as-measured figure without that extra load accounted separately.

## Related Benchmarks

- [Codex vs rla on Linux](codex-vs-rla-linux.md) — earlier graphical-window, streaming, and PTY comparisons
- [Codex vs rla on Windows](codex-vs-rla-windows.md) — Windows comparison
