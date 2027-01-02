# Native tools

`bash` output is truncated to the last 2000 lines or 50 KiB inline (whichever is
hit first) and saves full output up to a 1 MiB cap in a workspace-relative
`.rla-outputs` file; output exceeding 1 MiB terminates the command and reports
the cap with narrowing guidance. Silent commands with exit code 0 return
`"(no output)"`. Background processes rotate logs within a 1 MiB cap.

`read` supports text files and images (`.jpg`, `.jpeg`, `.png`, `.gif`, `.webp`,
`.bmp`, sent as image attachments). Text responses are truncated to 2000 lines
or 50 KiB (whichever is hit first) and accept 1-indexed `offset` and `limit`
parameters.

Web tools (`web_fetch`, `web_search`, `browser`) are enabled by default; set
`RLA_WEB_TOOLS=0` to disable them. `web_search` output is bounded and reports
truncation when exceeded.

Browser operations use owned, per-session chromedp contexts. Remote attach is
operator opt-in, restricted to an explicit loopback websocket endpoint, and
opens a new owned tab without closing the user's browser or other tabs.

The browser tool supports `open`/`navigate`, `snapshot` (with inline interactive
refs `[e1]`, `[e2]`, ... and 1-indexed line `offset` pagination under a 32 KiB
UTF-8-safe cap), `click`, `type`, `select`, `press`, `scroll`, `wait`, `eval`,
`screenshot` (viewport or `text="full"`, saved under the state directory's
`screenshots` folder and attached as an image response), `back`/`forward`/`reload`,
`tabs`, `dialog`, and `upload`. Browser pages are not retained across backend
restarts, so open the URL again after resuming.

`RLA_BROWSER_HEADED=1` opts into an owned headed Chromium context. `RLA_BROWSER_ATTACH`
must be a direct `ws://loopback/devtools/browser/...` endpoint with no credentials,
query, or fragment. Each action honors cancellation and has a 30-second bound.

`web_search` uses Exa's public MCP search endpoint by default; no API key is
required for that route. Search queries are sent to Exa, and availability and
rate limits are controlled by the service. In Ask mode the search requires
approval. A configured custom adapter takes priority, followed by `EXA_API_KEY`
and `TINYFISH_API_KEY` if present.

Set `RLA_SEARCH_URL` to configure a custom search adapter at startup. It receives
`POST {"query":"...","num_results":N}` and may use `RLA_SEARCH_API_KEY` as
`X-Api-Key`; HTTPS is required except for loopback HTTP test endpoints, and
cross-origin redirects are rejected.
