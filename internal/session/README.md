# Session runtime

History is append-only JSONL at `<root>/<session-id>/history.jsonl`; `session.json`
contains the session's working directory and model selection. A history record's
`id` and `parentId` form the session tree. `Subscribe(id, after)` first replays
records after the cursor, then delivers live events; the buffered channel is
bounded, so a client that falls behind must resubscribe from its last cursor.
The cursor is the event sequence, not the JSONL entry count: transient stream
deltas advance it too, while durable entries store their corresponding event
sequence so a reconnect cannot skip the final assistant message.

Event `type` values emitted by the runtime are `message` (submitted user text),
runner-defined streaming events (usually `text` or `tool`), `permission`, and
`error`. Runner event payloads are in `data`; human-readable text is in `text`.
Permission events use `data` for provider-specific details and `text` for the
allow/deny result. `Snapshot.active`, `Snapshot.queued`, `turnId`, and `seq`
allow a reconnecting frontend to resume execution state without replaying a turn.
