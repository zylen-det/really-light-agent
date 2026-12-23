#!/usr/bin/env bash
set -euo pipefail

cd "$(dirname "${BASH_SOURCE[0]}")/.."

# Stop only the automatically managed daemon for the selected state directory.
python3 - <<'PYTHON'
import os
import signal
import time
from pathlib import Path

root = os.environ.get("RLA_STATE") or os.path.join(
    os.environ.get("XDG_STATE_HOME") or os.path.expanduser("~/.local/state"), "rla"
)
root = os.path.abspath(root)
pids = []
for entry in Path("/proc").iterdir():
    if not entry.name.isdigit():
        continue
    try:
        args = (entry / "cmdline").read_bytes().split(b"\0")
        args = [os.fsdecode(x) for x in args if x]
        if not any(a.startswith("--serve") for a in args) or "--state" not in args:
            continue
        cwd = os.readlink(entry / "cwd")
        state = os.path.abspath(os.path.join(cwd, args[args.index("--state") + 1]))
        if state != root:
            continue
        tok_match = "--token-file" in args and os.path.abspath(os.path.join(cwd, args[args.index("--token-file") + 1])) == os.path.join(root, "daemon.token")
        url_match = "--url-file" in args and os.path.abspath(os.path.join(cwd, args[args.index("--url-file") + 1])) == os.path.join(root, "daemon.url")
        if tok_match or url_match:
            os.kill(int(entry.name), signal.SIGTERM)
            pids.append(int(entry.name))
    except (OSError, IndexError):
        continue

for _ in range(100):
    alive = []
    for pid in pids:
        try:
            status = Path(f"/proc/{pid}/stat").read_text().split(") ", 1)[1][0]
            if status != "Z":
                alive.append(pid)
        except (OSError, IndexError):
            pass
    if not alive:
        break
    time.sleep(0.1)
else:
    raise SystemExit("Daemon did not stop; refusing to start another one.")
PYTHON

exec go run ./cmd/rla
