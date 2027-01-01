<p align="center">
  <img src="assets/logo.svg" alt="rla logo" width="240" />
</p>

# rla

A **Really Light Agent** with built-in browser control, web search, and MCP support.

Light by design: **300 MiB** total PSS for 20 idle frontends (including the shared daemon) and **996 tokens** (`o200k_base`) for a `"hello"` request in `v0.6.1` with all 7 built-in tools enabled. See [Benchmarks](#benchmarks) and the [full benchmark report](.benchmark/benchmark.md).

![rla session](artifacts/tui/session.png)

## Benchmarks

### Lightness (20 idle frontends & `"hello"` tokens, Linux, `o200k_base`)

Measured on the same four harness versions used in the task benchmark (strictly isolated `HOME`, zero personal skills):

| Agent | 20 Idle Frontends (PSS) | "hello" Tokens (`o200k_base`) | Idle CPU (10s) | Architecture |
| --- | ---: | ---: | ---: | --- |
| **`rla`** `v0.6.1` (7 tools) | **300 MiB** (1.0x) | **996** (1.0x) | **0.0%** | Shared daemon (24 MiB) + 20 thin frontends |
| Codex `0.179.0` (8 tools) | 962 MiB (3.2x) | 7,566 (7.6x) | 2.0% | Shared app-server (223 MiB) + 20 frontends |
| pi `1.12.0` (4 tools) | 1,624 MiB (5.4x) | 1,179 (1.2x) | **0.0%** | 20 full Node processes, no shared backend |
| opencode `v2.4.3` (12 tools) | 2,235 MiB (7.5x) | 5,941 (6.0x) | 9.1% | Shared server (294 MiB) + 20 TUIs |

Broader ecosystem comparisons (Claude Code, Crush, agy) are in the [full benchmark report](.benchmark/benchmark.md).

### Task benchmark (440 runs: 2 models × 2 suites × 4 harnesses)

110 tasks per harness across **Terminal-Bench 2.0** (30 tasks) and **SWE-bench-Live** (25 valid tasks) on both **Codex `gpt-6-luna` (`xhigh`)** and **DeepSeek V4.1 Flash (`high`)** — zero manual outlier exclusions:

| Harness | Pass / Total | Total Tokens | Uncached In | Paired vs `rla` (Raw / Geomean) | Container RAM (avg) |
| --- | ---: | ---: | ---: | --- | ---: |
| **`rla`** `v0.6.1` (7 tools) | 62 / 110 (56.4%) | 36.99M | **2.11M** | — | **62 MiB** |
| `pi` `1.12.0` (4 tools) | **64 / 110 (58.2%)** | **34.34M** | 2.63M | +17.3% / **-13.5%** (`n=57`, 32/57 wins) | 119 MiB |
| `opencode` `v2.4.3` (12 tools) | 62 / 110 (56.4%) | 42.52M | 2.50M | +10.8% / **-45.4%** (`n=56`, 43/56 wins) | 304 MiB |
| `codex` `0.179.0` | 62 / 110 (56.4%) | 78.75M | 2.91M | **-63.4%** / **-67.3%** (`n=54`, 51/54 wins) | 112 MiB |

Per-suite breakdowns (with cached/uncached/output tokens, DeepSeek USD cost, and container CPU), K=3 variance check, selected task lists, and full methodology are in the [full benchmark report](.benchmark/benchmark.md).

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
