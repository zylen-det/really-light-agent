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
  for (let i = 0; i < 4; i++) await Promise.resolve();
};

describe("WebSocketAcpClient", () => {
  const originalWebSocket = globalThis.WebSocket;

  afterEach(() => {
    FakeWebSocket.instances = [];
    globalThis.WebSocket = originalWebSocket;
  });

  it("emits permission.resolved and elicitation.resolved after responding", async () => {
    globalThis.WebSocket = FakeWebSocket as unknown as typeof WebSocket;
    const client = new WebSocketAcpClient("ws://127.0.0.1:8788");
    const events: AcpEvent[] = [];
    client.subscribe((event) => events.push(event));

    const initPromise = client.initialize({
      protocolVersion: 2,
      info: { name: "test", version: "0.1.0" },
    });
    await flush();
    const socket = FakeWebSocket.instances[0]!;
    socket.receive({ jsonrpc: "2.0", id: socket.sent[0]!.id, result: { protocolVersion: 2, info: { name: "rla", version: "0.1.0" } } });
    await initPromise;

    socket.receive({
      jsonrpc: "2.0",
      id: 99,
      method: "session/request_permission",
      params: {
        sessionId: "sess-1",
        toolCall: { toolCallId: "tc-1", title: "Run command" },
        options: [{ optionId: "allow-once", name: "Allow once", kind: "allow_once" }],
      },
    });

    await client.resolvePermission(99, { outcome: { outcome: "selected", optionId: "allow-once" } });
    await client.submitElicitation("elicit-1", { action: "accept", content: { ok: true } });

    expect(events.some((e) => e.type === "permission.resolved" && e.requestId === 99)).toBe(true);
    expect(events.some((e) => e.type === "elicitation.resolved" && e.requestId === "elicit-1")).toBe(true);
    client.close();
  });

  it("tracks newly created sessions so reconnect restores them", async () => {
    globalThis.WebSocket = FakeWebSocket as unknown as typeof WebSocket;
    const client = new WebSocketAcpClient("ws://127.0.0.1:8788");

    const initPromise = client.initialize({
      protocolVersion: 2,
      info: { name: "test", version: "0.1.0" },
    });
    await flush();
    const socket1 = FakeWebSocket.instances[0]!;
    socket1.receive({ jsonrpc: "2.0", id: socket1.sent[0]!.id, result: { protocolVersion: 2, info: { name: "rla", version: "0.1.0" } } });
    await initPromise;

    const createPromise = client.createSession({ cwd: "/repo", agentId: "rla" });
    await Promise.resolve();
    const createMsg = socket1.sent.find((m) => m.method === "session/new")!;
    socket1.receive({ jsonrpc: "2.0", id: createMsg.id, result: { sessionId: "sess-new" } });
    await createPromise;

    // Simulate disconnect + reconnect timer firing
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
      const reinitMsg = socket2.sent.find((m) => m.method === "initialize")!;
      socket2.receive({ jsonrpc: "2.0", id: reinitMsg.id, result: { protocolVersion: 2, info: { name: "rla", version: "0.1.0" } } });
      await flush();

      const reloadMsg = socket2.sent.find((m) => m.method === "session/load");
      expect(reloadMsg?.params).toMatchObject({ sessionId: "sess-new", cwd: "/repo" });
    } finally {
      globalThis.setTimeout = originalSetTimeout;
      client.close();
    }
  });
});
