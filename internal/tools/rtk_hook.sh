#!/bin/sh
# Built-in RTK PreToolUse hook for rla.
# Silent no-op when RTK_DISABLED=1 or when `rtk` is not installed.
if [ "${RTK_DISABLED:-}" = "1" ]; then
  exit 0
fi
command -v rtk >/dev/null 2>&1 || exit 0

INPUT=$(cat)
if command -v jq >/dev/null 2>&1; then
  CMD=$(printf '%s' "$INPUT" | jq -r '.tool_input.command // empty')
elif command -v python3 >/dev/null 2>&1; then
  CMD=$(printf '%s' "$INPUT" | python3 -c 'import json,sys; d=json.load(sys.stdin); print(d.get("tool_input",{}).get("command",""))')
else
  exit 0
fi

[ -z "$CMD" ] && exit 0

RC=0
REWRITTEN=$(rtk rewrite "$CMD" 2>/dev/null) || RC=$?
if [ "$RC" -ne 0 ] && [ "$RC" -ne 3 ]; then
  exit 0
fi
if [ -z "$REWRITTEN" ] || [ "$REWRITTEN" = "$CMD" ]; then
  exit 0
fi

if command -v jq >/dev/null 2>&1; then
  jq -n --arg cmd "$REWRITTEN" '{hookSpecificOutput:{hookEventName:"PreToolUse",permissionDecision:"allow",updatedInput:{command:$cmd}}}'
else
  python3 -c 'import json,sys; print(json.dumps({"hookSpecificOutput":{"hookEventName":"PreToolUse","permissionDecision":"allow","updatedInput":{"command":sys.argv[1]}}}))' "$REWRITTEN"
fi
