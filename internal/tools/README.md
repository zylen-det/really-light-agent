# Native tools

Command output over 50 KiB is kept in a workspace-relative `.rla-outputs` file
up to a 1 MiB cap; the result includes the byte count and 4 KiB head and tail
previews, including when the command fails. Output exceeding 1 MiB terminates
the command and reports the cap with narrowing guidance. Background commands
rotate logs within a 1 MiB cap. Smaller outputs are returned inline. `read` limits each
response to 2000 lines or 50 KiB and reports total lines plus the next `start` line
or `byte_offset`; `byte_limit` can be used with `byte_offset` for long lines.
`web_search` output is bounded and reports truncation when exceeded.

Browser operations use owned, per-session chromedp contexts. Remote attach is
operator opt-in, restricted to an explicit loopback websocket endpoint, and
opens a new owned tab without closing the user's browser or other tabs.

The browser `snapshot` action reads page text; `screenshot` saves a PNG under
the state directory's `screenshots` folder and returns its path. Browser pages
are not retained across backend restarts, so open the URL again after resuming.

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
