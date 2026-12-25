import { afterEach, describe, expect, it } from "bun:test";
import type { AcpEvent } from "../types/acp";
import { WebSocketAcpClient } from "./websocket-acp-client";

class FakeWebSocket {
  static OPEN = 1;
  static instances: FakeWebSocket[] = [];
  readyState = FakeWebSocket.OPEN;
  sent: Array<Record<string, unknown>> = [];
  #listeners = new Map<string, Set<(event: unknown) => void>>();

  constructor(readonly url: string) {
    FakeWebSocket.instances.push(this);
    queueMicrotask(() => this.#dispatch("open", {}));
  }

  addEventListener(type: string, listener: (event: unknown) => void) {
    let set = this.#listeners.get(type);
    if (!set) {
      set = new Set();
      this.#listeners.set(type, set);
    }
    set.add(listener);
  }

  send(raw: string) {
    this.sent.push(JSON.parse(raw) as Record<string, unknown>);
  }

  close() {
    this.readyState = 3;
    this.#dispatch("close", {});
  }

  receive(payload: unknown) {
    this.#dispatch("message", { data: JSON.stringify(payload) });
  }

  #dispatch(type: string, event: unknown) {
    for (const listener of this.#listeners.get(type) ?? []) {
      listener(event);
    }
  }
}

const flush = async () => {
  for (let i = 0; i < 6; i++) await Promise.resolve();
};

describe("WebSocketAcpClient (unified rla protocol)", () => {
  const originalWebSocket = globalThis.WebSocket;

  afterEach(() => {
    FakeWebSocket.instances = [];
    globalThis.WebSocket = originalWebSocket;
  });

  it("emits permission.requested and permission.resolved via rla/session/event + rla/permission/resolve", async () => {
    globalThis.WebSocket = FakeWebSocket as unknown as typeof WebSocket;
    const client = new WebSocketAcpClient("ws://127.0.0.1:8788");
    const events: AcpEvent[] = [];
    client.subscribe((event) => events.push(event));

    const initPromise = client.initialize({
      protocolVersion: 1,
      clientInfo: { name: "test", version: "0.1.0" },
    });
    await flush();
    const socket = FakeWebSocket.instances[0]!;
    expect(socket.sent[0]!.method).toBe("rla/initialize");
    socket.receive({ jsonrpc: "2.0", id: socket.sent[0]!.id, result: { protocolVersion: 1, info: { name: "really-light-agent", version: "0.1.0" } } });
    await initPromise;

    socket.receive({
      jsonrpc: "2.0",
      method: "rla/session/event",
      params: {
        seq: 5,
        type: "permission",
        sessionId: "sess-1",
        data: { id: "perm-1", tool: "command", description: "Run command" },
      },
    });

    expect(events.some((e) => e.type === "permission.requested" && e.requestId === "perm-1")).toBe(true);

    const resolvePromise = client.resolvePermission("perm-1", { outcome: { outcome: "selected", optionId: "allow" } });
    await flush();
    const resolveMsg = socket.sent.find((m) => m.method === "rla/permission/resolve")!;
    expect(resolveMsg.params).toEqual({ sessionId: "sess-1", permissionId: "perm-1", allow: true });
    socket.receive({ jsonrpc: "2.0", id: resolveMsg.id, result: {} });
    await resolvePromise;

    expect(events.some((e) => e.type === "permission.resolved" && e.requestId === "perm-1")).toBe(true);
    client.close();
  });

  it("tracks newly created sessions so reconnect restores them via rla/initialize + rla/session/subscribe", async () => {
    globalThis.WebSocket = FakeWebSocket as unknown as typeof WebSocket;
    const client = new WebSocketAcpClient("ws://127.0.0.1:8788");

    const initPromise = client.initialize({
      protocolVersion: 1,
      clientInfo: { name: "test", version: "0.1.0" },
    });
    await flush();
    const socket1 = FakeWebSocket.instances[0]!;
    socket1.receive({ jsonrpc: "2.0", id: socket1.sent[0]!.id, result: { protocolVersion: 1, info: { name: "really-light-agent", version: "0.1.0" } } });
    await initPromise;

    const createPromise = client.createSession({ cwd: "/repo", agentId: "rla" });
    await flush();
    const createMsg = socket1.sent.find((m) => m.method === "rla/session/new")!;
    socket1.receive({ jsonrpc: "2.0", id: createMsg.id, result: { id: "sess-new", cwd: "/repo", model: "m1", permissionMode: "ask" } });
    await flush();
    const modelsMsg = socket1.sent.find((m) => m.method === "rla/provider/models")!;
    socket1.receive({ jsonrpc: "2.0", id: modelsMsg.id, result: { models: ["m1"] } });
    await flush();
    const reasonMsg = socket1.sent.find((m) => m.method === "rla/session/reasoning-options")!;
    socket1.receive({ jsonrpc: "2.0", id: reasonMsg.id, result: { options: [] } });
    await createPromise;

    const originalSetTimeout = globalThis.setTimeout;
    let scheduledReconnect: (() => void) | undefined;
    (globalThis as unknown as { window: { setTimeout: typeof setTimeout; clearTimeout: typeof clearTimeout } }).window = {
      setTimeout: ((fn: () => void) => {
        scheduledReconnect = fn;
        return 1 as unknown as ReturnType<typeof setTimeout>;
      }) as typeof setTimeout,
      clearTimeout: (() => {}) as typeof clearTimeout,
    };

    try {
      socket1.close();
      expect(scheduledReconnect).toBeDefined();
      scheduledReconnect!();
      await flush();

      const socket2 = FakeWebSocket.instances[1]!;
      const reinitMsg = socket2.sent.find((m) => m.method === "rla/initialize")!;
      socket2.receive({ jsonrpc: "2.0", id: reinitMsg.id, result: { protocolVersion: 1, info: { name: "really-light-agent", version: "0.1.0" } } });
      await flush();

      const reloadMsg = socket2.sent.find((m) => m.method === "rla/session/subscribe");
      expect(reloadMsg?.params).toMatchObject({ sessionId: "sess-new", limit: 80 });
    } finally {
      globalThis.setTimeout = originalSetTimeout;
      client.close();
    }
  });
});
