import { mkdtemp, rm } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";

export {};

const daemonURL = process.env.VITE_ACP_WS_URL ?? "ws://127.0.0.1:8788";
const timeout = (milliseconds: number) => new Promise<never>((_, reject) => {
  setTimeout(() => reject(new Error(`Timed out after ${milliseconds}ms`)), milliseconds);
});

async function request(socket: WebSocket, id: number, method: string, params: unknown) {
  socket.send(JSON.stringify({ jsonrpc: "2.0", id, method, params }));
  return Promise.race([
    new Promise<unknown>((resolve, reject) => {
      const onMessage = (event: MessageEvent) => {
        const message = JSON.parse(String(event.data));
        if (message.id !== id) return;
        socket.removeEventListener("message", onMessage);
        if (message.error) reject(new Error(message.error.message ?? "ACP request failed"));
        else resolve(message.result);
      };
      socket.addEventListener("message", onMessage);
    }),
    timeout(15_000),
  ]);
}

const socket = new WebSocket(daemonURL);
try {
  await Promise.race([
    new Promise<void>((resolve, reject) => {
      socket.addEventListener("open", () => resolve(), { once: true });
      socket.addEventListener("error", () => reject(new Error(`Unable to connect to ACP daemon at ${daemonURL}`)), { once: true });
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
  const listed = await request(socket, 2, "session/list", {}) as { sessions?: Array<{ sessionId?: unknown; cwd?: unknown }> };
  if (!Array.isArray(listed.sessions)) throw new Error("session/list did not return an array");
  const smokeCwd = await mkdtemp(join(tmpdir(), "rla-webui-smoke-"));
  try {
    const created = await request(socket, 3, "session/new", { cwd: smokeCwd }) as { sessionId?: unknown };
    if (typeof created.sessionId !== "string") throw new Error("session/new did not return a sessionId");
    await request(socket, 4, "session/delete", { sessionId: created.sessionId });
  } finally {
    await rm(smokeCwd, { recursive: true, force: true });
  }
  const loadable = listed.sessions.find((session) => typeof session.sessionId === "string" && typeof session.cwd === "string");
  if (loadable) {
    await request(socket, 5, "session/load", {
      sessionId: loadable.sessionId,
      cwd: loadable.cwd,
      replayFrom: { type: "start" },
    });
  }
  console.log(`ACP smoke test connected directly to ${daemonURL}; listed ${listed.sessions.length} sessions; created and deleted a session; loaded ${loadable ? "one" : "none"}`);
} finally {
  socket.close();
}
