import { join, normalize } from "node:path";
import { AgentBridge, disposeAgentBridgeResources } from "./agent-bridge";

type SocketData = { bridge?: AgentBridge; clientId?: string };
type RetainedBridge = { bridge: AgentBridge; cleanupTimer?: ReturnType<typeof setTimeout> };

const hostname = process.env.ACP_HOST ?? "127.0.0.1";
const port = parsePort(process.env.ACP_SERVER_PORT ?? "8787");
const keepAliveMs = parseDuration(process.env.ACP_BRIDGE_KEEP_ALIVE_MS ?? "3600000");
const allowAnyOrigin = process.env.ACP_ALLOW_ANY_ORIGIN === "1";
const allowedOrigins = new Set(
  (process.env.ACP_ALLOWED_ORIGINS ?? "")
    .split(",")
    .map((origin) => origin.trim())
    .filter(Boolean),
);

function parsePort(value: string) {
  const parsed = Number(value);
  if (!Number.isInteger(parsed) || parsed < 1 || parsed > 65_535) throw new Error(`Invalid ACP_SERVER_PORT: ${value}`);
  return parsed;
}

function parseDuration(value: string) {
  const parsed = Number(value);
  if (!Number.isSafeInteger(parsed) || parsed < 0) throw new Error(`Invalid ACP_BRIDGE_KEEP_ALIVE_MS: ${value}`);
  return parsed;
}

function clientId(value: string | null) {
  return value && /^[A-Za-z0-9_-]{16,128}$/.test(value) ? value : crypto.randomUUID();
}

function errorMessage(error: unknown) {
  return error instanceof Error ? error.message : String(error);
}

function originAllowed(request: Request) {
  if (allowAnyOrigin) return true;
  const origin = request.headers.get("origin");
  if (!origin) return true;
  if (allowedOrigins.size > 0) return allowedOrigins.has(origin);
  try {
    const originHostname = new URL(origin).hostname;
    return originHostname === "localhost" || originHostname === "127.0.0.1" || originHostname === "[::1]";
  } catch {
    return false;
  }
}

function staticResponse(url: URL) {
  if (url.pathname === "/healthz") return Response.json({ ok: true, backend: "rla-agent-bridge", agent: "really-light-agent" });
  if (process.env.NODE_ENV === "development") return new Response("Not found", { status: 404 });

  const distRoot = normalize(join(import.meta.dir, "..", "dist"));
  const requested = normalize(join(distRoot, decodeURIComponent(url.pathname)));
  const path = requested.startsWith(`${distRoot}/`) ? requested : join(distRoot, "index.html");
  const file = Bun.file(path);
  return file.exists().then((exists) => exists ? new Response(file) : new Response(Bun.file(join(distRoot, "index.html"))));
}

const retainedBridges = new Map<string, RetainedBridge>();

function scheduleBridgeCleanup(id: string, retained: RetainedBridge) {
  if (retained.cleanupTimer) clearTimeout(retained.cleanupTimer);
  if (keepAliveMs === 0) {
    retainedBridges.delete(id);
    retained.bridge.dispose();
    return;
  }
  retained.cleanupTimer = setTimeout(() => {
    if (retainedBridges.get(id) !== retained || retained.bridge.attached) return;
    if (retained.bridge.activeWork) {
      scheduleBridgeCleanup(id, retained);
      return;
    }
    retainedBridges.delete(id);
    retained.bridge.dispose();
  }, keepAliveMs);
}

const server = Bun.serve<SocketData>({
  hostname,
  port,
  fetch(request, server) {
    const url = new URL(request.url);
    if (url.pathname === "/acp") {
      if (!originAllowed(request)) return new Response("Origin not allowed", { status: 403 });
      return server.upgrade(request, { data: { clientId: clientId(url.searchParams.get("clientId")) } })
        ? undefined
        : new Response("WebSocket upgrade required", { status: 426 });
    }
    return staticResponse(url);
  },
  websocket: {
    open(socket) {
      try {
        const id = socket.data.clientId ?? crypto.randomUUID();
        let retained = retainedBridges.get(id);
        if (!retained || retained.bridge.disposed) {
          if (retained?.cleanupTimer) clearTimeout(retained.cleanupTimer);
          retained?.bridge.dispose();
          retained = { bridge: new AgentBridge(socket) };
          retainedBridges.set(id, retained);
        } else {
          if (retained.cleanupTimer) clearTimeout(retained.cleanupTimer);
          retained.cleanupTimer = undefined;
          retained.bridge.attachSocket(socket);
        }
        socket.data.bridge = retained.bridge;
      } catch (error) {
        socket.send(JSON.stringify({ type: "error", message: errorMessage(error) }));
        socket.close(1011, "Unable to start agent bridge");
      }
    },
    message(socket, message) {
      void socket.data.bridge?.handle(message, socket);
    },
    close(socket) {
      const id = socket.data.clientId;
      const bridge = socket.data.bridge;
      if (!id || !bridge) return;
      const retained = retainedBridges.get(id);
      if (bridge.disposed) {
        if (retained?.bridge === bridge) {
          if (retained.cleanupTimer) clearTimeout(retained.cleanupTimer);
          retainedBridges.delete(id);
        }
        return;
      }
      if (bridge.detachSocket(socket) && retained?.bridge === bridge) scheduleBridgeCleanup(id, retained);
    },
  },
});

let shuttingDown = false;
const shutdown = () => {
  if (shuttingDown) return;
  shuttingDown = true;
  for (const retained of retainedBridges.values()) {
    if (retained.cleanupTimer) clearTimeout(retained.cleanupTimer);
    retained.bridge.dispose();
  }
  retainedBridges.clear();
  disposeAgentBridgeResources();
  server.stop(true);
  process.exit(0);
};
process.on("SIGINT", shutdown);
process.on("SIGTERM", shutdown);
process.on("exit", disposeAgentBridgeResources);

console.log(`ACP web backend listening on http://${server.hostname}:${server.port}`);
console.log(`Detached browser bridge cleanup interval: ${keepAliveMs === 0 ? "immediate (keep-alive disabled)" : `${keepAliveMs} ms (active work is retained)`}`);
console.log("Really Light Agent sessions are available across workspaces");
