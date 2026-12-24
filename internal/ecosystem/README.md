# Ecosystem management

`Manager` discovers `SKILL.md` metadata and manages trusted MCP server
configurations.

- **Skills**: Discovered from `.agents/skills` (state root and `~/.agents/skills`)
  and explicit paths; enabled skills are expanded into prompts via `@skill`
  references (`SkillContent`).
- **MCP**: Enabled, trusted servers connect per session, paginate `ListTools`
  on enable or session start, and cache schemas until toggled or closed. Tool
  definitions are injected natively as `mcp__<server>__<tool>` function tools
  via `internal/tools`, and calls are gated by `session.Request.Authorize`.
