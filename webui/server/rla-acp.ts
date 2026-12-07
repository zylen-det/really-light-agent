import { mkdir, unlink } from "node:fs/promises";
import { join, normalize, resolve } from "node:path";

type RpcErrorShape = { code?: number; message?: string; data?: unknown };

class RpcError extends Error {
  readonly code?: number;
  readonly data?: unknown;

  constructor(error: RpcErrorShape) {
    super(error.message ?? "ACP request failed");
    this.name = "RpcError";
    this.code = error.code;
    this.data = error.data;
  }
}

type RpcMessage = {
  jsonrpc?: string;
  id?: number;
  method?: string;
  params?: unknown;
  result?: unknown;
  error?: RpcErrorShape;
};

type Pending = {
  resolve(value: unknown): void;
  reject(error: Error): void;
};

type RequestHandler = (id: number, method: string, params: unknown) => Promise<unknown>;

class JsonRpcSocket {
  readonly #socket: WebSocket;
  readonly #pending = new Map<number, Pending>();
  #nextId = 1;
  #closed = false;
  onNotification?: (method: string, params: unknown) => void;
  onRequest?: RequestHandler;
  onClosed?: (message: string) => void;

  private constructor(socket: WebSocket) {
    this.#socket = socket;
    socket.addEventListener("message", (event) => this.#handle(String(event.data)));
    socket.addEventListener("close", () => this.#close("rla ACP connection closed"));
    socket.addEventListener("error", () => this.#close("rla ACP connection failed"));
  }

  static async connect(url: string) {
    const socket = new WebSocket(url);
    await new Promise<void>((resolveOpen, reject) => {
      const onOpen = () => {
        socket.removeEventListener("error", onError);
        resolveOpen();
      };
      const onError = () => {
        socket.removeEventListener("open", onOpen);
        reject(new Error(`Unable to connect to rla ACP at ${url}`));
      };
      socket.addEventListener("open", onOpen, { once: true });
      socket.addEventListener("error", onError, { once: true });
    });
    return new JsonRpcSocket(socket);
  }

  request<T>(method: string, params?: unknown): Promise<T> {
    if (this.#closed || this.#socket.readyState !== WebSocket.OPEN) {
      return Promise.reject(new Error("rla ACP connection is closed"));
    }
    const id = this.#nextId++;
    return new Promise<T>((resolveRequest, reject) => {
      this.#pending.set(id, {
        resolve: (value) => resolveRequest(value as T),
        reject,
      });
      this.#socket.send(JSON.stringify({ jsonrpc: "2.0", id, method, params }));
    });
  }

  close() {
    this.#close("rla ACP connection closed");
    this.#socket.close();
  }

  #send(message: RpcMessage) {
    if (!this.#closed && this.#socket.readyState === WebSocket.OPEN) this.#socket.send(JSON.stringify(message));
  }

  #handle(raw: string) {
    let message: RpcMessage;
    try {
      message = JSON.parse(raw) as RpcMessage;
    } catch {
      return;
    }

    if (typeof message.method === "string") {
      if (typeof message.id !== "number") {
        this.onNotification?.(message.method, message.params);
        return;
      }
      void this.#handleRequest(message.id, message.method, message.params);
      return;
    }

    if (typeof message.id !== "number") return;
    const pending = this.#pending.get(message.id);
    if (!pending) return;
    this.#pending.delete(message.id);
    if (message.error) pending.reject(new RpcError(message.error));
    else pending.resolve(message.result);
  }

  async #handleRequest(id: number, method: string, params: unknown) {
    try {
      const result = this.onRequest ? await this.onRequest(id, method, params) : {};
      this.#send({ jsonrpc: "2.0", id, result });
    } catch (error) {
      this.#send({
        jsonrpc: "2.0",
        id,
        error: { code: -32603, message: error instanceof Error ? error.message : String(error) },
      });
    }
  }

  #close(message: string) {
    if (this.#closed) return;
    this.#closed = true;
    for (const pending of this.#pending.values()) pending.reject(new Error(message));
    this.#pending.clear();
    this.onClosed?.(message);
  }
}

export const rlaRoot = normalize(resolve(process.env.RLA_ROOT ?? process.cwd()));
const configuredStateRoot = process.env.RLA_STATE_ROOT?.trim()
  ? normalize(resolve(process.env.RLA_STATE_ROOT))
  : undefined;

class RlaDaemon {
  #child?: Bun.Subprocess;
  #url?: string;
  #start?: Promise<string>;
  #urlFile = join(process.env.TMPDIR ?? "/tmp", `agents-webui-rla-${crypto.randomUUID()}.url`);

  async url() {
    if (this.#url) return this.#url;
    this.#start ??= this.#startDaemon();
    try {
      this.#url = await this.#start;
      return this.#url;
    } catch (error) {
      this.#start = undefined;
      throw error;
    }
  }

  async dispose() {
    try { await unlink(this.#urlFile); } catch { /* already gone */ }
    this.#child?.kill();
    this.#child = undefined;
    this.#url = undefined;
    this.#start = undefined;
  }

  async #startDaemon() {
    if (configuredStateRoot) await mkdir(configuredStateRoot, { recursive: true });
    const configuredBinary = process.env.RLA_BIN;
    const command = configuredBinary ? [configuredBinary] : [Bun.which("rla") ?? "rla"];
    const args = [
      ...command,
      "--serve",
      ...(configuredStateRoot ? ["--state", configuredStateRoot] : []),
      "--listen", "127.0.0.1:0",
      "--url-file", this.#urlFile,
    ];
    this.#child = Bun.spawn(args, {
      cwd: process.env.RLA_WORKDIR ?? process.cwd(),
      stdin: "ignore",
      stdout: "pipe",
      stderr: "pipe",
      env: { ...process.env, ...(configuredStateRoot ? { RLA_STATE: configuredStateRoot } : {}) },
    });
    void this.#logOutput();

    for (let attempt = 0; attempt < 300; attempt += 1) {
      if (await Bun.file(this.#urlFile).exists()) {
        const url = (await Bun.file(this.#urlFile).text()).trim();
        if (url) return url;
      }
      await Bun.sleep(50);
    }
    throw new Error(`Timed out starting rla from ${rlaRoot}`);
  }

  async #logOutput() {
    const stderr = this.#child?.stderr;
    if (!stderr || typeof stderr === "number") return;
    const decoder = new TextDecoder();
    const reader = stderr.getReader();
    while (true) {
      const next = await reader.read();
      if (next.done) break;
      const text = decoder.decode(next.value, { stream: true }).trimEnd();
      if (text) console.error(`[rla webui] ${text}`);
    }
  }
}

const daemon = new RlaDaemon();

export type RlaCallbacks = {
  update(sessionId: string, update: Record<string, unknown>): void;
  requestPermission(id: number, params: unknown): Promise<unknown>;
  closed(message: string): void;
};

export class RlaAdapter {
  readonly #rpc: JsonRpcSocket;
  readonly #callbacks: RlaCallbacks;
  #initialized = false;

  private constructor(rpc: JsonRpcSocket, callbacks: RlaCallbacks) {
    this.#rpc = rpc;
    this.#callbacks = callbacks;
    rpc.onNotification = (method, params) => {
      if (method !== "session/update") return;
      const value = record(params);
      const sessionId = typeof value.sessionId === "string" ? value.sessionId : "";
      const update = record(value.update);
      if (sessionId && typeof update.sessionUpdate === "string") callbacks.update(sessionId, update);
    };
    rpc.onRequest = (id, method, params) => {
      if (method !== "session/request_permission") throw new Error(`Unsupported rla client request: ${method}`);
      return callbacks.requestPermission(id, params);
    };
    rpc.onClosed = callbacks.closed;
  }

  static async connect(callbacks: RlaCallbacks) {
    const rpc = await JsonRpcSocket.connect(await daemon.url());
    return new RlaAdapter(rpc, callbacks);
  }

  async initialize() {
    if (this.#initialized) return this.#initializeResponse;
    this.#initializeResponse = await this.#rpc.request<Record<string, unknown>>("initialize", {
      protocolVersion: 2,
    });
    this.#initialized = true;
    return this.#initializeResponse;
  }

  #initializeResponse?: Record<string, unknown>;

  listSessions() {
    return this.#rpc.request<{ sessions?: unknown[] }>("session/list", { limit: 1000 });
  }

  newSession(cwd: string) {
    return this.#rpc.request<Record<string, unknown>>("session/new", { cwd });
  }

  loadSession(sessionId: string) {
    return this.#rpc.request<Record<string, unknown>>("session/load", {
      sessionId,
      replayFrom: { type: "start" },
    });
  }

  closeSession(sessionId: string) {
    return this.#rpc.request("session/close", { sessionId });
  }

  deleteSession(sessionId: string) {
    return this.#rpc.request("session/delete", { sessionId });
  }

  prompt(sessionId: string, prompt: unknown[]) {
    const images = prompt.filter((item): item is { type: "image"; data: string; mimeType: string; name?: string } => typeof item === "object" && item !== null && (item as { type?: string }).type === "image");
    if (images.length) {
      const text = prompt.filter((item): item is { type: "text"; text: string } => typeof item === "object" && item !== null && (item as { type?: string }).type === "text").map((item) => item.text).join("\n");
      return this.#rpc.request("_rla/session/prompt-images", { sessionId, prompt: text, images: images.map((image, index) => ({ name: image.name ?? `image-${index + 1}`, mediaType: image.mimeType, data: image.data })) });
    }
    return this.#rpc.request("session/prompt", { sessionId, prompt });
  }

  cancel(sessionId: string) {
    return this.#rpc.request("session/cancel", { sessionId });
  }

  resolveConfig(sessionId: string, configId: string, type: string, value: unknown) {
    return this.#rpc.request<Record<string, unknown>>("session/set_config_option", {
      sessionId,
      configId,
      type,
      value,
    });
  }

  close() {
    this.#rpc.close();
  }
}

export async function disposeRlaResources() {
  await daemon.dispose();
}

function record(value: unknown): Record<string, unknown> {
  return value !== null && typeof value === "object" && !Array.isArray(value) ? value as Record<string, unknown> : {};
}
