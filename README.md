# rla

**Really Light Agent.** Codex-grade throughput and built-in capabilities (`browser`, `web_search`, `web_fetch`), paired with Pi-style lean context management.

See the [Linux](.benchmark/codex-vs-rla-linux.md) and [Windows](.benchmark/codex-vs-rla-windows.md) benchmarks for startup and resource comparisons with Codex. These measurements do not evaluate model throughput.

![rla command palette](artifacts/tui/current-commands.png)

## Install

On Linux x86-64, install the latest release with:

```sh
curl -fsSL https://github.com/zylen-det/really-light-agent/releases/latest/download/install.sh | sh
```

Review the installer at [`scripts/install.sh`](scripts/install.sh) before running it.

The installer verifies the downloaded binary against the release SHA-256 file
and installs it to `~/.local/bin/rla`. Set `RLA_INSTALL_DIR` to choose a
custom directory, or `RLA_VERSION=v1.0.0` to select a specific release. The
installer is included starting with releases created after this change; older
releases may not contain it.

On Windows x86-64, download `rla-windows-amd64.exe` and `SHA256SUMS.txt` from
[Releases](https://github.com/zylen-det/really-light-agent/releases), verify the
file's SHA-256 hash, and place it in a directory on your PATH. Windows binaries
are cross-compiled and have not yet been fully validated on Windows.

## Why another agent?

Most coding agents force a trade-off between raw capability and overhead. `rla` cuts the bloat without cutting the tools:

- **Codex performance, Pi hygiene:** Full native toolset—including headless `browser` control, `web_search`, and `web_fetch`—running on a minimal, transparent context footprint.
- **Persistent daemon, multi-client sessions:** Frontend and backend are decoupled. Close the TUI and the agent keeps working. Attach multiple frontends to the same session with zero configuration—every client sees the live stream and can send messages concurrently.
- **Zero-scroll history navigation:** Jump directly to any point in the session tree with `/jumpto`, or hit `Esc` to browse and search the transcript with full Vim keybindings (`j`/`k`, `gg`/`G`, `/`, `n`/`N`).
- **Flexible model routing:** Connects to any provider supported by [Fantasy](https://github.com/charmbracelet/fantasy) (Charmbracelet), a native custom `codex` backend, or any custom OpenAI-compatible endpoint—including local runtimes like `llama.cpp`.
- **Automatic `rtk` integration:** Detects `rtk` on your system and uses it automatically to compress command output; silently falls back if not installed.

## Architecture

`rla` separates the TUI client from the background session daemon:

- **Detached execution:** Closing a terminal window disconnects the frontend without interrupting active turns or killing background tasks. Reconnect anytime to pick up where it left off.
- **Multi-frontend sync:** Multiple TUI instances can attach to a single session out of the box—no extra flags or setup required. State, streaming tokens, and user inputs stay synchronized across all connected views.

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

`rla` also supports MCP servers through explicit trusted configuration.

## Providers

Configure models via `/connect` or your config file:

- **Fantasy providers:** Out-of-the-box support for all model providers integrated with Charmbracelet's Fantasy library.
- **Native Codex:** Built-in custom `codex` provider implementation.
- **Custom & Local:** Bring any custom endpoint or local inference server (e.g., `llama.cpp`).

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
| `/compact` | Compact context before the next turn |
| `/mcp connect` | Open the MCP connection form |
| `/mcp list` | List and toggle global MCP servers |
| `/mcp connect NAME stdio COMMAND` | Register a local MCP command (confirmation required) |
| `/mcp connect NAME http HTTPS_URL` | Register an HTTPS MCP server (confirmation required) |
| `/skill install` | Open the skill installation form |
| `/skill list` | List and toggle global skills (`/skills` is an alias) |
| `/skill install ABSOLUTE_PATH [NAME]` | Install a local skill directory (confirmation required) |
| `/connect` | Connect a model provider |
| `/backend` | Connect to another ACP backend |
| `/disconnect` | Disconnect this frontend |
| `/settings` | View session settings and edit model, reasoning, or permission mode |
| `/help` | Show keyboard shortcuts and commands |
| `/exit` | Quit the TUI |


### Command palette and ecosystem management

Type `/` or press `Ctrl+K` to open the command palette. Select `skill` or
`mcp` and press Space to see its subcommands; Esc returns to the parent menu.
The install and connect forms accept Enter to review the requested change and
Esc to cancel. Direct command arguments remain available as shown above.

Skills and MCP servers are enabled or disabled globally. Use their `list`
menus and press Enter on an item to toggle it. Installing a skill copies a local
directory containing `SKILL.md`; registering an MCP server requires an explicit
confirmation. MCP registration does not test or start the server: connections
are made lazily when authorized use requires them. HTTP endpoints require HTTPS.

### State files

Session metadata is stored at `<state-root>/sessions/<session-id>/session.json`,
and history is stored beside it as `history.jsonl`. Global skill and MCP
settings are stored at `<state-root>/ecosystem.json`. The default state root is
`$RLA_STATE`, then `$XDG_STATE_HOME/rla`, then `~/.local/state/rla`; use
`--state` to override it. Session branch and fork operations do not roll back
or isolate files in the working directory.

## Shortcuts

Press `Esc` to enter Vim browse mode for friction-free transcript navigation; press `i`, `a`, or `Enter` to drop back into input mode.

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

## Manual release

Run **Actions → Manual release → Run workflow**, select the source branch,
enter a new tag such as `v1.0.0`, and optionally mark it as a prerelease. The
workflow runs the Linux test suite, builds Linux and Windows amd64 executables,
and publishes them with SHA-256 checksums to a GitHub Release. The repository
must allow the workflow to write contents. Windows binaries are cross-compiled;
this workflow does not yet run the application or tests on Windows.
