import { mkdtemp, rm } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";

export {};

const port = 18_787;
const backend = Bun.spawn(["bun", "server/index.ts"], {
  stdout: "pipe",
  stderr: "pipe",
  env: {
    ...process.env,
    NODE_ENV: "development",
    ACP_SERVER_PORT: String(port),
  },
});

const timeout = (milliseconds: number) => new Promise<never>((_, reject) => {
  setTimeout(() => reject(new Error(`Timed out after ${milliseconds}ms`)), milliseconds);
});

async function waitForBackend() {
  for (let attempt = 0; attempt < 50; attempt += 1) {
    try {
      const response = await fetch(`http://127.0.0.1:${port}/healthz`);
      if (response.ok) return;
    } catch {
      // Backend may still be starting.
    }
    await Bun.sleep(100);
  }
  throw new Error("Backend did not become healthy");
}

async function request(socket: WebSocket, id: number, method: string, params: unknown) {
  socket.send(JSON.stringify({ type: "request", id, method, params }));
  return Promise.race([
    new Promise<unknown>((resolve, reject) => {
      const onMessage = (event: MessageEvent) => {
        const message = JSON.parse(String(event.data));
        if (message.id !== id) return;
        socket.removeEventListener("message", onMessage);
        if (message.type === "error") reject(new Error(message.message));
        else resolve(message.result);
      };
      socket.addEventListener("message", onMessage);
    }),
    timeout(15_000),
  ]);
}

try {
  await waitForBackend();
  const socket = new WebSocket(`ws://127.0.0.1:${port}/acp`);
  await Promise.race([
    new Promise<void>((resolve, reject) => {
      socket.addEventListener("open", () => resolve(), { once: true });
      socket.addEventListener("error", () => reject(new Error("WebSocket connection failed")), { once: true });
    }),
    timeout(5_000),
  ]);
  const initialized = await request(socket, 1, "initialize", {
    protocolVersion: 2,
    info: { name: "smoke-test", version: "0.1.0" },
    capabilities: { elicitation: { form: {} } },
  }) as { info?: { name?: string }; protocolVersion?: number };
  if (initialized.info?.name !== "really-light-agent" || initialized.protocolVersion !== 2) {
    throw new Error(`Unexpected initialize response: ${JSON.stringify(initialized)}`);
  }
  const available = await request(socket, 2, "listAgents", {}) as { agents?: Array<{ id?: unknown }> };
  if (!available.agents?.some((agent) => agent.id === "rla")) {
    throw new Error("Expected the dedicated rla agent");
  }
  const listed = await request(socket, 3, "listSessions", {}) as { sessions?: Array<{ sessionId?: unknown; cwd?: unknown; agentId?: unknown }> };
  if (!Array.isArray(listed.sessions)) throw new Error("session/list did not return an array");
  const smokeCwd = await mkdtemp(join(tmpdir(), "rla-webui-smoke-"));
  try {
    const created = await request(socket, 4, "createSession", { cwd: smokeCwd, agentId: "rla" }) as { sessionId?: unknown };
    if (typeof created.sessionId !== "string") throw new Error("createSession did not return a sessionId");
    await request(socket, 5, "deleteSession", { sessionId: created.sessionId, agentId: "rla" });
  } finally {
    await rm(smokeCwd, { recursive: true, force: true });
  }
  const loadable = listed.sessions.find((session) => typeof session.sessionId === "string" && typeof session.cwd === "string");
  if (loadable) {
    await request(socket, 6, "resumeSession", {
      sessionId: loadable.sessionId,
      agentId: "rla",
      cwd: loadable.cwd,
      replayFrom: { type: "start" },
    });
  }
  console.log(`Smoke test connected to ${initialized.info.name}; listed ${listed.sessions.length} workspace sessions; created an arbitrary-cwd session; loaded ${loadable ? "one" : "none"}`);
  socket.close();
} finally {
  backend.kill();
  await backend.exited;
}
