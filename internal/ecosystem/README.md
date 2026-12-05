# Ecosystem discovery

`Manager` discovers lightweight SKILL.md metadata, trusted local plugin
manifests, and trusted MCP descriptors. Discovery never launches a process or
connects to a server. Callers must pass a session authorization callback to
`Read`; resources are bounded to 512 KiB and addressed through `xd://skills/`,
`xd://plugins/`, or `xd://mcp/` URIs. MCP process/HTTP clients are lazy and
session-owned: they start only when an authorized tool call or discovery asks
for them, and are closed with the ecosystem manager.
