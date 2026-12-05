# rla

Headless usage:

```sh
go run ./cmd/rla "summarize this project"
go run ./cmd/rla --json "list the files"
go run ./cmd/rla --resume SESSION_ID "continue"
```

Run the ACP WebSocket daemon on loopback with `go run ./cmd/rla --serve --listen 127.0.0.1:4317`, or use `--stdio` for a process-hosted ACP client. State and append-only session history default to `$XDG_STATE_HOME/rla` (or `~/.local/state/rla`); override with `--state` or `RLA_STATE`.

Coding tools require runtime permission and are denied automatically in non-interactive headless mode.
When `rtk` is available on the backend's PATH, the command tool uses it to rewrite supported commands for shorter output. Unsupported commands or unavailable RTK run normally. The permission prompt shows both the original and rewritten command. Set `RTK_DISABLED=1` in the backend environment to disable rewriting; output files contain the output produced by the executed command, including any RTK filtering.
In the TUI, approve a permission request with Ctrl+Y or deny it with Ctrl+N.
In the composer, use Ctrl+V to attach a clipboard image (Linux: `wl-paste` on Wayland or `xclip` on X11), or enter `/image /path/to/image` to attach a local PNG, JPEG, GIF, or WebP. Add a question and press Enter to send; delete the `[Image #n]` marker to remove an attachment. Images are limited to 4 MiB in total per message, saved in the session history, and require a vision-capable model. Image attachments are currently available through the TUI, not standard ACP prompts.
Press Esc to leave the composer and browse without losing the draft. In browse
mode, `j`/`k` scroll, `gg`/`G` go to the first/latest message, `/` searches
saved messages, and `n`/`N` move between matches. Press `i` or Enter to return
to the composer. Ctrl+C interrupts the current turn in either mode; queued turns
remain queued. `/exit` exits the TUI.
Use `/permission` to choose Ask or YOLO for the current session. YOLO automatically approves subsequent tool permission requests, including commands and network or MCP operations; it does not add a sandbox or bypass tool validation and trust checks. Pending requests still need an answer. The mode is saved per session and restored after backend restarts, including YOLO; switch back to Ask to require approval again.
The `/resume` picker searches session titles and paths; titles use the first user prompt.
`/reasoning` opens the current model's supported effort choices; choose `default` to clear the override. Models without advertised reasoning controls show no choices. `/reasoning high` remains available as a direct, validated command.

With no prompt, the command starts the shared loopback daemon and opens the fullscreen TUI. Use `--connect ws://host:port --token TOKEN` to connect to an explicitly managed daemon. Provider metadata can be managed without exposing secrets:

To use an existing ChatGPT login in the local Codex CLI, run `codex login` if needed, then choose `codex/default` or another `codex/…` model in `/model`. The daemon needs `codex` on its PATH and access to a file-backed Codex login (`$CODEX_HOME/auth.json` or `~/.codex/auth.json`). rla reads the access token to call the Codex Responses endpoint and delegates token refresh to the Codex CLI; it does not copy or write the login file. Requests run through the same Fantasy agent, history, tools, and permission flow as other providers. This Codex endpoint is not the public OpenAI API and its protocol can change. The integration does not support Codex credentials stored only in a system keyring.

On Linux, run `./scripts/restart.sh` to stop the shared daemon for the current state directory and start the TUI with a freshly built daemon.

```sh
rla provider add --id local --base-url http://127.0.0.1:8080/v1 --model demo
rla provider list
rla provider refresh
rla plugin install --source /path/to/plugin --name my-plugin
```

Credentials are accepted from `RLA_API_KEY` or `provider add --key-stdin`; API keys are never command-line arguments or listed. Remote non-loopback ACP requires TLS.

`provider refresh` restores missing entries from the pinned local catalog and
preserves user overrides. It works offline.

Provider commands use the authenticated local daemon by default. To prepare a
state directory before manually starting a daemon, use `rla provider --offline add`.

The TUI defaults to 20 FPS. Set `--fps` to change its streaming refresh rate.
Slash commands include `/new`, `/resume`, `/fork`, `/tree`, `/jumpto`, `/model`,
`/reasoning`, `/compact`, `/context`, `/mcp`, `/skills`, `/plugins`,
`/connect`, `/backend`, `/disconnect`, `/settings`, and `/exit`. `/help` lists the available
commands. `/compact` schedules a durable context compaction before the next
turn; ecosystem commands list trusted metadata without starting MCP processes.
For discoverable interaction, press `/` on an empty composer or `Ctrl+K` to open
the command palette; type to filter, use `↑/↓` to select, `Enter` to run, `Tab`
to complete the selection, and `Esc` to close. The palette has its own search input and preserves the composer draft. `Shift+Enter` (or `Alt+Enter`) inserts a newline,
`↑/↓` recalls prompt history when the composer is empty, and the footer keeps
the cancel/scroll/send shortcuts plus TPS, TTFT, and context usage visible.
`/connect` opens a model-provider BYOK modal with an embedded provider-template
list plus provider ID, protocol, base URL, and a masked API-key field;
type to filter templates, use `↑`/`↓` to select, and `Tab`/`Shift+Tab` to change focus. In the template search, `Esc` first clears the query and then closes the dialog. The final
`Enter` sends a provider-specific List Models request. A failed request stays
visible with `Enter back`; a successful request shows the model count and
closes after one second. `/model` shows models from connected providers, including file-backed Codex login and providers configured with a key or explicitly added without one. It supports search, `↑`/`↓` selection, `Enter` apply, and `Esc` cancel. Legacy keyless providers using an unchanged built-in template may need to be connected again so their connection can be identified.
`/backend` retains the WebSocket backend modal; `/connect ws://... [token]`
remains accepted for compatibility.

Skills, plugins, and MCP servers are only enabled from an explicit operator
file passed with `--ecosystem-config`; project-local configuration is not
trusted automatically. The JSON file may contain `skills`, `plugins`, and
`mcp` arrays. Trusted MCP tools use the `xd://mcp/<server>/<tool>` path and
still require per-call permission.

Plugin installation is an explicit operator action. Local directories or HTTPS
Git URLs are copied into the state directory and their manifest is marked
trusted only after installation; arbitrary project plugin files are not
executed automatically.

Daemon persistence is the default. Operators may set `--idle-timeout 10m` on
an explicitly managed local daemon; shutdown occurs only after the timeout
while there are no clients and the session manager is not busy.

## ACP compatibility

The stdio adapter negotiates ACP v2 as the primary wire format and keeps a
schema-valid v1 compatibility path. Both versions support text prompts,
streaming updates, cancellation, permissions, model/reasoning configuration,
session persistence, and MCP stdio setup. v2 additionally exposes resumable
history replay, session listing/closing/deletion, config options, and session
forking. Unsupported multimodal blocks and transports are rejected or omitted
from advertised capabilities instead of being silently misinterpreted.

The WebSocket endpoint is a private `_rla` transport for the built-in shared
backend/TUI clients. It uses the same session manager and event cursors, so a
frontend can disconnect and reconnect without interrupting a turn. Remote
listeners require TLS plus bearer authentication; plaintext listeners are
restricted to loopback.

The ACP TCK v0.5.0 runs cleanly for the implemented v1 and v2 surfaces (with
capability-gated features intentionally skipped when not advertised). The
adapter remains deliberately thin and does not depend on an ACP SDK.
The built-in TUI uses a small `_rla` extension for compact scheduling and
trusted ecosystem metadata; ordinary ACP clients can ignore these methods.
