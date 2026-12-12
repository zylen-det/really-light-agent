import type {
  AcpClient,
  AcpEvent,
  AcpEventListener,
  AgentInfo,
  CreateElicitationResponse,
  DeleteSessionRequest,
  HistoryPage,
  InitializeRequest,
  InitializeResponse,
  ListSessionsRequest,
  ListSessionsResponse,
  NewSessionRequest,
  NewSessionResponse,
  PromptRequest,
  RequestId,
  RequestPermissionRequest,
  RequestPermissionResponse,
  ResumeSessionRequest,
  ResumeSessionResponse,
  SetSessionConfigOptionRequest,
  SetSessionConfigOptionResponse,
} from "../types/acp";

type RpcId = RequestId;
type RpcError = { code?: number; message?: string; data?: unknown };
type RpcMessage = {
  jsonrpc?: string;
  id?: RpcId;
  method?: string;
  params?: unknown;
  result?: unknown;
  error?: RpcError;
};
type Pending = { resolve(value: unknown): void; reject(error: Error): void };
type PermissionHandler = { sessionId: string; request: RequestPermissionRequest };

const key = (id: RpcId) => `${typeof id}:${String(id)}`;
const record = (value: unknown): Record<string, unknown> =>
  value !== null && typeof value === "object" && !Array.isArray(value) ? value as Record<string, unknown> : {};

class RpcErrorObject extends Error {
  readonly code?: number;
  readonly data?: unknown;
  constructor(error: RpcError) {
    super(error.message ?? "ACP request failed");
    this.name = "AcpRpcError";
    this.code = error.code;
    this.data = error.data;
  }
}

const endpointStorageKey = "rla.acp.endpoint";

const normalizeWebSocketUrl = (value: string) => {
  const trimmed = value.trim();
  if (!trimmed) throw new Error("Daemon URL is empty");
  const withScheme = /^[a-z][a-z0-9+.-]*:\/\//i.test(trimmed) ? trimmed : `ws://${trimmed}`;
  let parsed: URL;
  try {
    parsed = new URL(withScheme);
  } catch {
    throw new Error(`Invalid daemon URL: ${value}`);
  }
  if (parsed.protocol !== "ws:" && parsed.protocol !== "wss:") {
    throw new Error("Daemon URL must use ws:// or wss://");
  }
  return withScheme;
};

const storedWebSocketUrl = () => {
  try {
    return window.localStorage.getItem(endpointStorageKey)?.trim() || "";
  } catch {
    return "";
  }
};

const defaultWebSocketUrl = () => {
  const configured = import.meta.env.VITE_ACP_WS_URL?.trim();
  // The browser is a direct ACP client. Keep the local default explicit so
  // development does not silently depend on a Web UI proxy.
  return storedWebSocketUrl() || configured || "ws://127.0.0.1:8788";
};

/**
 * Browser transport for the native rla ACP endpoint. The browser speaks the
 * same JSON-RPC/ACP methods as the terminal client; there is no Web UI bridge.
 */
export class WebSocketAcpClient implements AcpClient {
  readonly #listeners = new Set<AcpEventListener>();
  readonly #pending = new Map<string, Pending>();
  readonly #permissionRequests = new Map<string, PermissionHandler>();
  #url: string;
  #socket?: WebSocket;
  #connecting?: Promise<WebSocket>;
  #nextRequestId = 1;
  #initialized = false;
  #initializeRequest?: InitializeRequest;
  #resumed = new Map<string, ResumeSessionRequest>();
  #closedByUser = false;
  #hasConnected = false;
  #reconnectTimer?: number;
  #reconnectAttempt = 0;

  constructor(url = defaultWebSocketUrl()) {
    this.#url = url;
  }

  endpoint() { return this.#url; }

  async setEndpoint(url: string): Promise<void> {
    const next = normalizeWebSocketUrl(url);
    if (next === this.#url && this.#socket?.readyState === WebSocket.OPEN) return;
    this.#url = next;
    try {
      window.localStorage.setItem(endpointStorageKey, next);
    } catch {
      // Storage may be unavailable (private mode); the in-memory URL still works.
    }
    this.#resetConnection("ACP endpoint changed");
  }

  #resetConnection(reason: string) {
    const socket = this.#socket;
    this.#socket = undefined;
    this.#connecting = undefined;
    this.#initialized = false;
    this.#hasConnected = false;
    this.#reconnectAttempt = 0;
    if (this.#reconnectTimer !== undefined) {
      window.clearTimeout(this.#reconnectTimer);
      this.#reconnectTimer = undefined;
    }
    const error = new Error(reason);
    for (const pending of this.#pending.values()) pending.reject(error);
    this.#pending.clear();
    this.#permissionRequests.clear();
    // The close handler ignores sockets that are no longer current, so this
    // teardown does not trigger a reconnect to the previous daemon.
    if (socket) socket.close(1000, reason);
  }

  subscribe(listener: AcpEventListener) {
    this.#listeners.add(listener);
    return () => this.#listeners.delete(listener);
  }

  async initialize(request: InitializeRequest): Promise<InitializeResponse> {
    this.#initializeRequest = request;
    this.#closedByUser = false;
    const response = await this.#request<InitializeResponse>("initialize", request);
    this.#initialized = true;
    this.#emit({ type: "connection.changed", state: "ready" });
    return response;
  }

  listAgents(): Promise<{ agents: AgentInfo[] }> {
    // ACP does not require an agent catalogue. rla exposes one fixed agent.
    return Promise.resolve({ agents: [{ id: "rla", name: "rla", description: "rla ACP v2 agent" }] });
  }

  async listSessions(request: ListSessionsRequest = {}): Promise<ListSessionsResponse> {
    const result = await this.#request<Record<string, unknown>>("session/list", request);
    const sessions = Array.isArray(result.sessions) ? result.sessions.map((value) => {
      const session = record(value);
      return {
        sessionId: String(session.sessionId ?? ""),
        cwd: String(session.cwd ?? ""),
        model: typeof session.model === "string" ? session.model : undefined,
        reasoningEffort: typeof session.reasoningEffort === "string" ? session.reasoningEffort : undefined,
        title: typeof session.title === "string" && session.title ? session.title : "Untitled session",
        updatedAt: typeof session.updatedAt === "string" && !Number.isNaN(Date.parse(session.updatedAt))
          ? session.updatedAt
          : new Date(0).toISOString(),
        agentId: "rla" as const,
        agentName: "rla",
      };
    }).filter((session) => session.sessionId) : [];
    return { ...result, sessions } as ListSessionsResponse;
  }

  async createSession(request: NewSessionRequest): Promise<NewSessionResponse> {
    const response = await this.#request<NewSessionResponse>("session/new", stripAgent(request));
    if (response?.sessionId) {
      this.#resumed.set(response.sessionId, {
        sessionId: response.sessionId,
        agentId: request.agentId,
        cwd: request.cwd,
        additionalDirectories: request.additionalDirectories,
      });
    }
    return response;
  }

  async resumeSession(request: ResumeSessionRequest): Promise<ResumeSessionResponse> {
    this.#resumed.set(request.sessionId, request);
    try {
      return await this.#request("session/load", stripAgent(request));
    } catch (error) {
      this.#resumed.delete(request.sessionId);
      throw error;
    }
  }

  async closeSession(request: { sessionId: string }): Promise<void> {
    await this.#request("session/close", request);
    this.#resumed.delete(request.sessionId);
  }

  async deleteSession(request: DeleteSessionRequest): Promise<ListSessionsResponse> {
    const result = await this.#request("session/delete", { sessionId: request.sessionId });
    this.#resumed.delete(request.sessionId);
    return this.listSessions().then((listed) => {
      // The native response is an empty object; the client API returns the
      // refreshed list so all browser views can update their sidebar.
      return listed ?? result as ListSessionsResponse;
    });
  }

  async sendPrompt(request: PromptRequest): Promise<void> {
    const images = request.prompt.filter((item): item is { type: "image"; data: string; mimeType: string; name?: string } =>
      typeof item === "object" && item !== null && (item as { type?: string }).type === "image");
    if (images.length) {
      const text = request.prompt.filter((item): item is { type: "text"; text: string } =>
        typeof item === "object" && item !== null && (item as { type?: string }).type === "text")
        .map((item) => item.text).join("\n");
      await this.#request("_rla/session/prompt-images", {
        sessionId: request.sessionId,
        prompt: text,
        images: images.map((image, index) => ({
          name: image.name ?? `image-${index + 1}`,
          mediaType: image.mimeType,
          data: image.data,
        })),
      });
      return;
    }
    await this.#request("session/prompt", request);
  }

  async cancel(sessionId: string): Promise<void> {
    await this.#request("session/cancel", { sessionId });
  }

  async resolvePermission(requestId: RequestId, response: RequestPermissionResponse): Promise<void> {
    const pending = this.#permissionRequests.get(key(requestId));
    if (!pending) throw new Error(`Unknown permission request ${String(requestId)}`);
    await this.#respond(requestId, response);
    this.#permissionRequests.delete(key(requestId));
    this.#emit({ type: "permission.resolved", requestId, response });
  }

  async submitElicitation(requestId: RequestId, response: CreateElicitationResponse): Promise<void> {
    await this.#respond(requestId, response);
    this.#emit({ type: "elicitation.resolved", requestId, response });
  }

  setConfigOption(request: SetSessionConfigOptionRequest): Promise<SetSessionConfigOptionResponse> {
    return this.#request("session/set_config_option", request);
  }

  historyBefore(sessionId: string, before: number, limit = 80): Promise<HistoryPage> {
    return this.#request<HistoryPage>("_rla/session/replay-before", { sessionId, before, limit });
  }

  close() {
    this.#closedByUser = true;
    if (this.#reconnectTimer !== undefined) window.clearTimeout(this.#reconnectTimer);
    this.#reconnectTimer = undefined;
    this.#socket?.close();
  }

  #scheduleReconnect() {
    if (this.#closedByUser || !this.#initializeRequest || !this.#hasConnected || this.#reconnectTimer !== undefined) return;
    const delay = Math.min(10_000, 500 * 2 ** Math.min(this.#reconnectAttempt++, 4));
    this.#reconnectTimer = window.setTimeout(() => {
      this.#reconnectTimer = undefined;
      void this.#connect().then(() => { this.#reconnectAttempt = 0; }).catch(() => this.#scheduleReconnect());
    }, delay);
  }

  #emit(event: AcpEvent) {
    for (const listener of this.#listeners) listener(event);
  }

  async #request<Response>(method: string, params?: unknown): Promise<Response> {
    const socket = await this.#connect();
    const id = this.#nextRequestId++;
    const message = { jsonrpc: "2.0", id, method, params };
    return new Promise<Response>((resolve, reject) => {
      this.#pending.set(key(id), { resolve: (value) => resolve(value as Response), reject });
      try { socket.send(JSON.stringify(message)); }
      catch (error) {
        this.#pending.delete(key(id));
        reject(error instanceof Error ? error : new Error(String(error)));
      }
    });
  }

  async #respond(id: RpcId, result: unknown) {
    const socket = await this.#connect();
    socket.send(JSON.stringify({ jsonrpc: "2.0", id, result }));
  }

  #connect(): Promise<WebSocket> {
    if (this.#socket?.readyState === WebSocket.OPEN) return Promise.resolve(this.#socket);
    if (this.#connecting) return this.#connecting;
    this.#emit({ type: "connection.changed", state: "connecting" });
    const promise = new Promise<WebSocket>((resolve, reject) => {
      const socket = new WebSocket(this.#url);
      this.#socket = socket;
      let opened = false;
      socket.addEventListener("open", () => {
        opened = true;
        const reconnecting = this.#hasConnected;
        this.#hasConnected = true;
        if (!reconnecting) {
          resolve(socket);
          return;
        }
        void this.#restore(socket).then(() => resolve(socket)).catch((error) => {
          socket.close();
          reject(error instanceof Error ? error : new Error(String(error)));
        });
      }, { once: true });
      socket.addEventListener("message", (event) => this.#handleMessage(String(event.data)));
      socket.addEventListener("error", () => {
        if (!opened) reject(new Error(`Unable to connect to ACP backend at ${this.#url}`));
      });
      socket.addEventListener("close", () => {
        // A stale socket was superseded by setEndpoint; ignore its teardown so
        // the new endpoint and any in-flight connection stay intact.
        if (this.#socket !== socket) return;
        const error = new Error("ACP backend connection closed");
        for (const pending of this.#pending.values()) pending.reject(error);
        this.#pending.clear();
        this.#socket = undefined;
        this.#connecting = undefined;
        this.#initialized = false;
        if (!this.#closedByUser) {
          this.#emit({ type: "connection.changed", state: "disconnected" });
          this.#scheduleReconnect();
        }
      });
    }).finally(() => {
      if (this.#connecting === promise) this.#connecting = undefined;
    });
    this.#connecting = promise;
    return promise;
  }

  async #restore(socket: WebSocket) {
    if (!this.#initializeRequest || this.#closedByUser) return;
    try {
      const initializeId = this.#nextRequestId++;
      const initialized = new Promise<InitializeResponse>((resolve, reject) => {
        this.#pending.set(key(initializeId), { resolve: (value) => resolve(value as InitializeResponse), reject });
      });
      socket.send(JSON.stringify({ jsonrpc: "2.0", id: initializeId, method: "initialize", params: this.#initializeRequest }));
      await initialized;
      this.#initialized = true;
      for (const request of this.#resumed.values()) {
        if (socket.readyState !== WebSocket.OPEN) return;
        const id = this.#nextRequestId++;
        const replay = { ...stripAgent(request), replayFrom: request.replayFrom ?? { type: "recent", limit: 80 } };
        const done = new Promise<void>((resolve, reject) => this.#pending.set(key(id), { resolve, reject }));
        socket.send(JSON.stringify({ jsonrpc: "2.0", id, method: "session/load", params: replay }));
        await done;
      }
      this.#emit({ type: "connection.changed", state: "ready" });
    } catch (error) {
      this.#emit({ type: "toast", message: error instanceof Error ? error.message : String(error) });
    }
  }

  #handleMessage(raw: string) {
    let message: RpcMessage;
    try { message = JSON.parse(raw) as RpcMessage; }
    catch { this.#emit({ type: "toast", message: "Invalid ACP backend message" }); return; }

    if (typeof message.method === "string") {
      if (message.method === "session/update") {
        const params = record(message.params);
        const update = record(params.update);
        const sessionId = typeof params.sessionId === "string" ? params.sessionId : "";
        if (sessionId && typeof update.sessionUpdate === "string") {
          this.#emit({ type: "session.update", notification: { sessionId, update } as never });
        }
        return;
      }
      if (message.method === "session/request_permission") {
        const params = record(message.params);
        const sessionId = String(params.sessionId ?? "");
        const toolCall = record(params.toolCall);
        const request: RequestPermissionRequest = {
          sessionId,
          title: typeof toolCall.title === "string" ? toolCall.title : "Allow tool operation?",
          subject: { type: "tool_call", toolCall } as never,
          options: Array.isArray(params.options) ? params.options as never : [],
        };
        this.#permissionRequests.set(key(message.id ?? null), { sessionId, request });
        this.#emit({ type: "permission.requested", requestId: message.id ?? null, request });
        return;
      }
      // Subscription events are useful to native clients but not part of the
      // browser UI path. Do not answer notifications or leak internal events.
      return;
    }

    if (message.id === undefined) return;
    const pending = this.#pending.get(key(message.id));
    if (!pending) return;
    this.#pending.delete(key(message.id));
    if (message.error) {
      const error = new RpcErrorObject(message.error);
      this.#emit({ type: "toast", message: error.message });
      pending.reject(error);
    } else pending.resolve(message.result);
  }
}

function stripAgent(request: object) {
  const { agentId: _agentId, ...params } = request as Record<string, unknown> & { agentId?: unknown };
  return params;
}

export const acpClient: AcpClient = new WebSocketAcpClient();
