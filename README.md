<p align="center">
  <img src="assets/logo.svg" alt="rla logo" width="240" />
</p>

# rla

A **Really Light Agent** with built-in browser control, web search, and MCP support.

Light by design: **322 MiB** total PSS for 20 idle frontends (including the shared daemon) in the [lightness benchmark](#lightness-benchmark), and **~1,164 tokens** (est., 4,658 chars) for a `"hello"` request in `v0.6.0` with all 7 built-in tools enabled. See [Lightness benchmark](#lightness-benchmark), [Task benchmark](#task-benchmark), the [full 2026-12-25 report](.benchmark/lightness-2026-12-25.md), and earlier [Linux](.benchmark/codex-vs-rla-linux.md) and [Windows](.benchmark/codex-vs-rla-windows.md) benchmarks.

![rla session](artifacts/tui/session.png)

## Lightness benchmark

Measured 2026-12-23 to 2026-12-26 on one Linux machine, default-vs-default ([full report and token breakdowns](.benchmark/lightness-2026-12-25.md)):

| Agent | 20 Idle Frontends (PSS) | "hello" Tokens (`o200k_base`) | Architecture |
| --- | ---: | ---: | --- |
| Claude Code `2.1.318` | 2,624 MiB (8.1x) | 18,465 (24.5x) | One full process per window, no shared backend |
| agy (Antigravity CLI) `1.6.4` | 2,464 MiB (7.7x) | not measured | One full process per window in this state; shared-server mode exists but a plain launch did not start or attach one |
| opencode `v2.4.3` | 2,234 MiB (6.9x) | 7,485 (9.9x) | 20 TUIs + shared server (285.7 MiB) |
| pi `1.7.0` | 1,394 MiB (4.3x) | 1,274 (1.7x) | One full process per window, no shared backend |
| Codex `0.179.0` | 1,376 MiB (range 1,372–1,380) (4.3x) | 6,667 (8.8x) | Default shared app-server, heavy frontends |
| Crush `v0.104.0` | 727 MiB (726–728) (2.3x) | 14,981 (19.8x) | Default one full process per window |
| **rla** `v0.4.0` | **322 MiB** (avg of 318.3 / 326.3) (1x) | **755** (1x) | One shared daemon (~26 MiB) + thin frontends (13–17 MiB each) |

- **Memory**: 20 idle frontends in `120x40` PTYs in an empty directory (launched 0.12s apart, settled 60s, sampled again 10s later) with isolated `HOME`/state and a local fake endpoint. PSS from `/proc/<pid>/smaps_rollup` (shared pages apportioned among processes), including backend/daemon processes and excluding the terminal emulator.
- **Tokens**: Sent `"hello"` (real TUI, or `crush run` for Crush), intercepted the HTTP request, and counted system prompt + tool definitions + message with `tiktoken` `o200k_base` as a uniform yardstick (`rla`: system 0 + tools 754 + hello 1; `pi`: 559 + 714 + 1; `Claude Code`: 1,738 + 14,053 across 14 tools + 2,674 messages/env; `Crush`: 4,923 system + 9,979 across 30 tools + 79 reminder/hello).
- **Idle CPU (10s, single-core %)**: `rla` 0.0%, `pi` 0.0%, `Claude Code` 3.0%, `opencode` 7.6%, `Crush` 9.6%, `agy` ~0.3% (lifetime average).
- **Key caveats**: `Codex` includes 939 tokens of skills injection partly from the tester's own skills dir; `Claude Code` was tested in API-key mode (`claude-opus-5-5`, deferred tools unloaded); `pi` had no extensions; `opencode` includes its update prompt behavior; `Crush` was in default per-window mode; `agy` was measured 2026-12-26 not signed in (all 20 at the login screen, isolated `HOME` has no Google auth), so 2,464 MiB is a pre-login lower bound — signed-in idle would likely be heavier — and its hello tokens are not measured because agy is bound to Google sign-in with no custom-endpoint/API-key option to intercept; `rla` with the tester's real config measured 287.3 MiB (~287–326 MiB observed range, 322 MiB is the conservative isolated-config average).
- **v0.6.0 `"hello"` note**: After adding a concise dynamic system prompt (`<tools>`, `<rules>`, `<model>`, `<cwd>`) and full single-paragraph tool schemas, `v0.6.0` sends **4,658 chars** (`~1,164` tokens at `chars/4`: 972-char system prompt + 3,491-char schemas) with all 7 built-in tools enabled — still lighter than 4-tool `pi`.
- These are idle/startup figures on one machine, not a fixed ratio everywhere — active use grows all of them. See [`.benchmark/lightness-2026-12-25.md`](.benchmark/lightness-2026-12-25.md) for full details.

## Task benchmark

Single-run comparison (2026-12-29) of `rla` (`v0.6.0` prompt/tool layout, all 7 tools enabled) against `pi 1.12.0` (4 tools) and `opencode 1.19.6` on SWE-bench-Live (10 tasks) and a 15-task Terminal-Bench 2.0 subset (core 10 + extension 5):

| Suite & Model | `rla` (7 tools) | `pi 1.12.0` (4 tools) | `opencode 1.19.6` |
| --- | ---: | ---: | ---: |
| **SWE-bench-Live 10** (`deepseek-v4.1-flash`, high) | **5/10** · **4.39M** tok · **680s** | 3/10 · 5.90M tok · 861s | 5/10 · 4.58M tok · 1,083s |
| **Terminal-Bench 2.0 Core 10** (`deepseek-v4.1-flash`, high) | 8/10 · 1.67M tok (med **30.8k**) · **527s** | **9/10** · 0.67M tok (med 46.0k) · 625s | 8/10 · 1.96M tok (med 90.6k) · 1,146s |
| **Terminal-Bench 2.0 Ext 5** (`deepseek-v4.1-flash`, high) | **5/5** · **352k** tok · **271s** | 5/5 · 572k tok · 280s | 5/5 · 482k tok · 369s |
| **Terminal-Bench 2.0 Core 10** (`gpt-6-luna`, xhigh) | **9/10** · **981k** tok · **1,171s** | 8/10 · 1,125k tok · 1,287s | 9/10 · 2,454k tok · 2,766s |

- **Paired common-pass tokens**: On Codex `gpt-6-luna` Core 10 (8 common-pass tasks), `rla` used **21.4% fewer tokens than `pi`** and **68.6% fewer than `opencode`**. On DeepSeek Ext 5 (5/5 all), `rla` used **38.5% fewer tokens than `pi`** and **27.1% fewer than `opencode`**.
- **Container footprint (whole container, 5s `docker stats` avg)**: `rla` averaged **46–68 MiB** RAM (peak 176–865 MiB) vs `pi` **69–91 MiB** and `opencode` **585–623 MiB** (peak 2.85–3.87 GiB). `rla` had **0 KV cache drops** across all runs.
- **Caveat**: Single run per task/harness; 1–2 task pass-rate differences are within run-to-run variance. On DeepSeek Core 10, `rla`'s total tokens were skewed by one failing task (`sanitize-git-repo`, 1.20M); median across all 10 tasks was 30.8k.

## Install

### Linux (x86-64)

```sh
curl -fsSL https://github.com/zylen-det/really-light-agent/releases/latest/download/install.sh | sh
```

### Windows (x86-64)

Download `rla-windows-amd64.exe` from the [latest release](https://github.com/zylen-det/really-light-agent/releases/latest), optionally rename it to `rla.exe`, and add its directory to your user `PATH` environment variable so you can run `rla` from any terminal.

### Build from source

Requires Go (matching [go.mod](go.mod)). To embed the Web UI into the binary, also install [Bun](https://bun.sh):

```sh
git clone https://github.com/zylen-det/really-light-agent.git
cd really-light-agent
go build ./cmd/rla
```

To build with the embedded Web UI (matching release binaries):

```sh
cd webui && bun install && bun run build && cd ..
cp -r webui/dist cmd/rla/webui_dist
go build -tags webui ./cmd/rla
```

Run `rla` to start the TUI and a local daemon automatically. Use `/connect` to set up a model provider (or log in with `codex login` to use `codex/default` with your Codex CLI quota).

## Why another agent?

- **Built-in tools** — Read text and images, edit files, run bash commands, browse the web, and search without plugins.
- **Persistent sessions** — Close the TUI while the agent works. Reconnect from another client at any time.
- **Lean context & cache-safe pruning** — Minimal system prompt, adaptive cache-aware read pruning, and automatic `rtk` output compression when available.
- **Single static binary** — Includes embedded Web UI and fallback root CA certificates so it runs out of the box even in minimal containers.

## Other features

- **History navigation** — Jump with `/jumpto`, or press `Esc` to browse and search with Vim keybindings.
- **Providers** — [Fantasy](https://github.com/charmbracelet/fantasy) providers, native Codex, and OpenAI-compatible endpoints including `llama.cpp`.
- **Integrations** — [Web UI](webui/README.md) (embedded in release binaries built with `-tags webui` and served by `rla --serve`, or run via `cd webui && bun run dev`) and [Herdr](https://github.com/herdrdev/herdr) support.
  - Web UI supports `/fork`, `/compact`, `/model [id]`, `/mcp`, `/skill`, `/connect`, `/new`, and `/help`. TUI-only commands currently include `/tree`, `/jumpto`, `/btw`, `/steer`, `/queue`, `/theme`, and `/clear`.

## Architecture

One daemon, multiple frontends. Clients attached to the same session share its state and live stream.

```text
  Herdr
    │
   TUI ────── Web UI ────── ACP Clients
    │            │               │
    └────────────┼───────────────┘
                 │ ACP
           ┌─────┴─────┐
           │ rla daemon│
           ├───────────┤
           │ Sessions  │
           │ Engine    │
           │ Tools     │
           │ Providers │
           └───────────┘
```

By default, `rla` probes `ws://127.0.0.1:8788` and reuses a running `rla`
daemon if found, or starts one there automatically (without a token by
default, so local clients like the Web UI can share the same daemon). If
port `8788` is occupied by a non-`rla` process or rejects authentication,
`rla` reports an error.

To use a different shared URL for both the client and auto-started daemon, pass
`--url` or set `RLA_URL`:

```sh
rla --url ws://127.0.0.1:9999
RLA_URL=ws://127.0.0.1:9999 rla --state /tmp/rla-2
```

**URL precedence** — `--url` → `$RLA_URL` → `ws://127.0.0.1:8788`. For
backwards compatibility, an explicit `--connect ws://...` overrides `--url` on
the client side (without auto-starting a daemon), and an explicit
`--serve <host:port>` overrides `--url` on the daemon side (bare `--serve` uses
`--url` / `$RLA_URL` / `127.0.0.1:8788`).

To run the daemon separately, choose a listen address.

```sh
rla --serve                # Listen on the default 127.0.0.1:8788
rla --serve 127.0.0.1:0    # Use a free ephemeral port and print the address
rla --serve 0.0.0.0:8788   # Listen on all IPv4 interfaces
```

You can also use `--token` or `--token-file` for authentication and
`--tls-cert` with `--tls-key` for encryption.

Use `--idle-timeout DURATION` to shut down after a period of inactivity, and
`--url-file PATH` to write the effective bound daemon URL for other clients
(`rla --connect ws://...`).

## Built-in tools

| Tool | Purpose |
| --- | --- |
| `read` | Read text files (`offset`/`limit`, 2,000 lines / 50 KB cap) and images (`.jpg`, `.png`, `.gif`, `.webp`, `.bmp`) |
| `bash` | Execute shell commands with optional `timeout`, 50 KB / 2,000-line inline cap (auto-accelerated via `rtk` if present) |
| `edit` | Targeted exact-text replacement (batched per file via `edits`) |
| `write` | Create or overwrite files |
| `web_fetch` | Fetch web pages |
| `web_search` | Search the web |
| `browser` | Browse and interact with web pages |

All 7 tools are enabled by default. Set `RLA_WEB_TOOLS=0` to disable `web_fetch`, `web_search`, and `browser` in offline or minimal environments. Use `/mcp connect` to add tools from an MCP server.

## Commands

| Command | Description |
| --- | --- |
| `/new` | Start a fresh session |
| `/resume` | Resume another session |
| `/fork [LEAF]` | Branch the current session (from the active branch or selected leaf) |
| `/btw <question>` | Ask a side question with current context |
| `/steer <message>` | Redirect the active turn at the next step |
| `/queue <message\|clear>` | Queue a follow-up message after this turn (or clear queued messages) |
| `/tree` | Browse history nodes and select an active branch |
| `/jumpto` | Jump directly to a history position |
| `/model` | Change the active model |
| `/reasoning` | Change reasoning effort |
| `/permission` | Choose `ask` or `yolo` |
| `/compact` | Toggle compaction for the next turn |
| `/image <path>` | Attach an image file (or paste an image with `Ctrl+V`) |
| `/mcp connect` | Open the MCP connection form |
| `/mcp list` | List and toggle global MCP servers |
| `/mcp connect NAME stdio COMMAND` | Register a local MCP command (confirmation required) |
| `/mcp connect NAME http URL` | Register an HTTP or HTTPS MCP server (confirmation required) |
| `/skill install` | Open the skill installation form |
| `/skill list` | List and toggle global skills (`/skills` is an alias) |
| `/skill install ABSOLUTE_PATH [NAME]` | Install a local skill directory (confirmation required) |
| `/extension` | Manage extensions and lifecycle hooks |
| `/ps` | Inspect and manage background processes |
| `/connect` | Connect a model provider (interactive template/BYOK form; credentials saved locally) |
| `/backend` | Connect to another ACP backend |
| `/disconnect` | Disconnect this frontend |
| `/settings` | View session settings and edit model, reasoning, permission mode, or system context |
| `/theme` | Manage color themes |
| `/help` | Show keyboard shortcuts and commands |
| `/exit` | Quit the TUI |

### CLI flags and JSONL output

- `rla --version` / `rla version`: print the build version and exit.
- `rla --json "prompt"`: emit one JSON object per line (`session.Event` with `type`, `turnId`, `text`, `data`, etc.). Streaming turns emit `delta` chunks during generation followed by a final `message` / `turn_end` event.

### Command palette and skills

Type `/` or press `Ctrl+K` to open the command palette. Select `skill` or
`mcp` and press `Space` for subcommands. Press `Enter` to review a change or `Esc` to go back.

Type `@` to select a skill. Only explicitly referenced skills are added to the model's context.

### Providers and models

Model lists for built-in providers come from the embedded [Catwalk](https://github.com/charmbracelet/catwalk) catalog (custom endpoints and providers without a catalog entry still discover models via `/models`). If Catwalk has not updated yet for a newly released model, open `/model` and type a custom model ID (for example `gemini/gemini-3-pro`) to select it directly.

### State files

| File | Purpose |
| --- | --- |
| `sessions/<id>/session.json` | Session metadata |
| `sessions/<id>/history.jsonl` | Conversation history |
| `providers.json` | Configured provider catalog and endpoints |
| `credentials.json` | Provider API keys (stored locally with `0600` file permissions; keep private) |
| `ecosystem.json` | Global skill and MCP settings |
| `system.md` | Global system instructions |

**State root precedence** — `--state` → `$RLA_STATE` → `$XDG_STATE_HOME/rla` → `~/.local/state/rla`

Branches and forks share the working directory. Switching branches does not restore files.

## Shortcuts

| Key | Action |
| --- | --- |
| `Ctrl+K` | Open command palette |
| `Ctrl+E` | Edit a long prompt |
| `Shift+Enter` | Insert a newline |
| `Ctrl+C` | Interrupt the active turn |
| `Esc` | Enter Vim browse mode |
| `i` / `a` / `Enter` | Return to input mode |
| `j` / `k` | Scroll transcript |
| `Ctrl+D` / `Ctrl+U` | Scroll half a page |
| `gg` / `G` | Scroll to top / bottom |
| `/` | Search transcript |
| `n` / `N` | Next / previous search result |
