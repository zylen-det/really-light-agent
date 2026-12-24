# rla

A **Really Light Agent** with built-in browser control, web search, and MCP support.

Runtime as light as Codex. See the [Linux](.benchmark/codex-vs-rla-linux.md) and [Windows](.benchmark/codex-vs-rla-windows.md) benchmarks.

Context as lean as Pi. A simple "hello" costs about 500 tokens.

![rla command palette](artifacts/tui/current-commands.png)

## Install

### Linux (x86-64)

```sh
curl -fsSL https://github.com/zylen-det/really-light-agent/releases/latest/download/install.sh | sh
```

### Windows (x86-64)

Download `rla-windows-amd64.exe` from the [latest release](https://github.com/zylen-det/really-light-agent/releases/latest).

### Build from source

Requires Go (matching [go.mod](go.mod)):

```sh
git clone https://github.com/zylen-det/really-light-agent.git
cd really-light-agent
go build ./cmd/rla
```

Run `rla` to start the TUI and a local daemon automatically. Use `/connect` to set up a model provider.

## Why another agent?

- **Built-in tools** — Browse the web, search code, and edit files without plugins.
- **Persistent sessions** — Close the TUI while the agent works. Reconnect from another client at any time.
- **Automatic output compression** — `rla` uses `rtk` to compress command output when available.

## Other features

- **History navigation** — Jump with `/jumpto`, or press `Esc` to browse and search with Vim keybindings.
- **Providers** — [Fantasy](https://github.com/charmbracelet/fantasy) providers, native Codex, and OpenAI-compatible endpoints including `llama.cpp`.
- **Integrations** — [Web UI](webui/README.md) and [Herdr](https://github.com/herdrdev/herdr) support.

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
| `read` | Read files |
| `write` | Write files |
| `edit` | Edit files |
| `grep` | Search file contents |
| `glob` | Find files by pattern |
| `command` | Run shell commands (auto-accelerated via `rtk` if present) |
| `web_fetch` | Fetch web pages |
| `web_search` | Search the web |
| `browser` | Browse and interact with web pages |

Use `/mcp connect` to add tools from an MCP server.

## Commands

| Command | Description |
| --- | --- |
| `/new` | Start a fresh session |
| `/resume` | Resume another session |
| `/fork [LEAF]` | Create a separate session from the active branch or selected leaf |
| `/tree` | Browse history nodes and select an active branch |
| `/jumpto` | Jump directly to a history position |
| `/model` | Change the active model |
| `/reasoning` | Change reasoning effort |
| `/permission` | Choose `ask` or `yolo` |
| `/compact` | Toggle compaction for the next turn |
| `/mcp connect` | Open the MCP connection form |
| `/mcp list` | List and toggle global MCP servers |
| `/mcp connect NAME stdio COMMAND` | Register a local MCP command (confirmation required) |
| `/mcp connect NAME http URL` | Register an HTTP or HTTPS MCP server (confirmation required) |
| `/skill install` | Open the skill installation form |
| `/skill list` | List and toggle global skills (`/skills` is an alias) |
| `/skill install ABSOLUTE_PATH [NAME]` | Install a local skill directory (confirmation required) |
| `/connect` | Connect a model provider |
| `/backend` | Connect to another ACP backend |
| `/disconnect` | Disconnect this frontend |
| `/settings` | View session settings and edit model, reasoning, or permission mode |
| `/help` | Show keyboard shortcuts and commands |
| `/exit` | Quit the TUI |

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
