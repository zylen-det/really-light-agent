# TUI PTY captures

These PNGs were rendered from a 100×24 real PTY running `rla` against the
fixture HTTP model through the normal WebSocket backend. The matching `.ansi`
files preserve the terminal stream used to build each image.

- `01-idle.png` — connected, empty composer
- `02-streaming.png` — user block and in-flight assistant Markdown
- `03-tool-execution.png` — compact tool block and assistant continuation
- `04-long-conversation.png` — bounded transcript with repeated turns
- `05-command-selection.png` — Ctrl-K command palette
