import type {
  AcpClient,
  AcpEvent,
  AcpEventListener,
  AgentInfo,
  CreateElicitationResponse,
  DeleteSessionRequest,
  EcosystemManagedItem,
  HistoryPage,
  InitializeRequest,
  InitializeResponse,
  ListSessionsRequest,
  ListSessionsResponse,
  NewSessionRequest,
  NewSessionResponse,
  PromptRequest,
  ProviderSummary,
  RequestId,
  RequestPermissionRequest,
  RequestPermissionResponse,
  ResumeSessionRequest,
  ResumeSessionResponse,
  SessionConfigOption,
  SessionEntry,
  SessionEvent,
  SessionSnapshot,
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
type PermissionHandler = { sessionId: string; permissionId: string; request: RequestPermissionRequest };

const key = (id: RpcId) => `${typeof id}:${String(id)}`;
const record = (value: unknown): Record<string, unknown> =>
  value !== null && typeof value === "object" && !Array.isArray(value) ? value as Record<string, unknown> : {};

class RpcErrorObject extends Error {
  readonly code?: number;
  readonly data?: unknown;
  constructor(error: RpcError) {
    super(error.message ?? "rla request failed");
    this.name = "RlaRpcError";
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
  if (storedWebSocketUrl()) return storedWebSocketUrl();
  if (configured) return configured;
  if (
    typeof window !== "undefined" &&
    (window.location.protocol === "http:" || window.location.protocol === "https:") &&
    window.location.port !== "5173" &&
    window.location.host
  ) {
    const scheme = window.location.protocol === "https:" ? "wss:" : "ws:";
    return `${scheme}//${window.location.host}`;
  }
  return "ws://127.0.0.1:8788";
};

function entryToEvent(entry: SessionEntry): SessionEvent {
  if (entry.event) return entry.event;
  return {
    seq: entry.seq ?? 0,
    type: entry.type ?? "",
    turnId: entry.turnId,
    messageId: entry.messageId,
    attempt: entry.attempt,
    status: entry.status,
    role: entry.role,
    text: entry.text,
    data: entry.data,
    timestamp: entry.timestamp,
  };
}

/**
 * Browser transport for the unified rla JSON-RPC 2.0 protocol over WebSocket.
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
    this.#resetConnection("rla endpoint changed");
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
    if (socket) socket.close(1000, reason);
  }

  subscribe(listener: AcpEventListener) {
    this.#listeners.add(listener);
    return () => this.#listeners.delete(listener);
  }

  async initialize(request: InitializeRequest): Promise<InitializeResponse> {
    this.#initializeRequest = { ...request, protocolVersion: 1 };
    this.#closedByUser = false;
    try {
      const response = await this.#request<InitializeResponse>("rla/initialize", this.#initializeRequest);
      this.#initialized = true;
      this.#emit({ type: "connection.changed", state: "ready" });
      return response;
    } catch (error) {
      this.#scheduleReconnect();
      throw error;
    }
  }

  listAgents(): Promise<{ agents: AgentInfo[] }> {
    return Promise.resolve({ agents: [{ id: "rla", name: "rla", description: "rla daemon" }] });
  }

  async listSessions(request: ListSessionsRequest = {}): Promise<ListSessionsResponse> {
    const result = await this.#request<Record<string, unknown>>("rla/session/list", request);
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
    const snap = await this.#request<SessionSnapshot>("rla/session/new", {
      cwd: request.cwd,
      model: request.model,
      reasoning: request.reasoning,
    });
    if (snap?.id) {
      this.#resumed.set(snap.id, {
        sessionId: snap.id,
        agentId: request.agentId,
        cwd: snap.cwd,
        additionalDirectories: request.additionalDirectories,
      });
    }
    const configOptions = await this.#buildConfigOptions(snap);
    return { sessionId: snap.id, configOptions };
  }

  async resumeSession(request: ResumeSessionRequest): Promise<ResumeSessionResponse> {
    this.#resumed.set(request.sessionId, request);
    try {
      const limit = request.replayFrom?.type === "start" ? 0 : (request.replayFrom?.limit ?? 80);
      const snap = await this.#request<SessionSnapshot>("rla/session/subscribe", {
        sessionId: request.sessionId,
        limit,
      });
      this.#emit({ type: "session.snapshot", snapshot: snap });
      for (const pending of snap.pending ?? []) {
        this.#registerPendingPermission(snap.id, pending.id, pending.tool ?? "", pending.description ?? "Allow tool operation?");
      }
      const configOptions = await this.#buildConfigOptions(snap);
      return {
        sessionId: snap.id,
        cwd: snap.cwd,
        model: snap.model,
        reasoningEffort: snap.reasoning,
        configOptions,
      };
    } catch (error) {
      this.#resumed.delete(request.sessionId);
      throw error;
    }
  }

  async closeSession(request: { sessionId: string }): Promise<void> {
    this.#resumed.delete(request.sessionId);
  }

  async deleteSession(request: DeleteSessionRequest): Promise<ListSessionsResponse> {
    await this.#request("rla/session/delete", { sessionId: request.sessionId });
    this.#resumed.delete(request.sessionId);
    return this.listSessions();
  }

  async sendPrompt(request: PromptRequest): Promise<void> {
    const images = request.prompt.filter((item): item is { type: "image"; data: string; mimeType: string; name?: string } =>
      typeof item === "object" && item !== null && item.type === "image");
    const text = request.prompt.filter((item): item is { type: "text"; text: string } =>
      typeof item === "object" && item !== null && item.type === "text")
      .map((item) => item.text).join("\n");
    await this.#request("rla/session/prompt", {
      sessionId: request.sessionId,
      prompt: text,
      mode: request.mode,
      ...(images.length > 0 ? {
        images: images.map((image, index) => ({
          name: image.name ?? `image-${index + 1}`,
          mediaType: image.mimeType,
          data: image.data,
        })),
      } : {}),
    });
  }

  async cancel(sessionId: string): Promise<void> {
    await this.#request("rla/session/cancel", { sessionId });
  }

  async resolvePermission(requestId: RequestId, response: RequestPermissionResponse): Promise<void> {
    const pending = this.#permissionRequests.get(key(requestId));
    if (!pending) throw new Error(`Unknown permission request ${String(requestId)}`);
    const allow = response.outcome.outcome === "selected" &&
      (response.outcome.optionId === "allow" || response.outcome.optionId === "allow_once" || response.outcome.optionId === "allow_always");
    await this.#request("rla/permission/resolve", {
      sessionId: pending.sessionId,
      permissionId: pending.permissionId,
      allow,
    });
    this.#permissionRequests.delete(key(requestId));
    this.#emit({ type: "permission.resolved", requestId, response });
  }

  async submitElicitation(requestId: RequestId, response: CreateElicitationResponse): Promise<void> {
    await this.#respond(requestId, response);
    this.#emit({ type: "elicitation.resolved", requestId, response });
  }

  async forkSession(sessionId: string): Promise<{ sessionId: string; title?: string; cwd?: string }> {
    const forked = await this.#request<SessionSnapshot>("rla/session/fork", { sessionId });
    return { sessionId: forked.id, title: forked.title, cwd: forked.cwd };
  }

  async compactSession(sessionId: string): Promise<{ queued: boolean; message: string }> {
    return this.#request("rla/session/compact", { sessionId });
  }

  async listProviders(): Promise<ProviderSummary[]> {
    return this.#request<ProviderSummary[]>("rla/provider/list", {});
  }

  async connectProvider(params: {
    id: string;
    name?: string;
    protocol?: string;
    baseUrl?: string;
    apiKey?: string;
  }): Promise<{ id: string; models: string[] }> {
    return this.#request("rla/provider/connect", {
      id: params.id,
      name: params.name,
      protocol: params.protocol,
      baseURL: params.baseUrl,
      apiKey: params.apiKey,
    });
  }

  async removeProvider(id: string): Promise<void> {
    await this.#request("rla/provider/remove", { id });
  }

  async listEcosystem(sessionId: string, kind: "mcp" | "skill" | "extension"): Promise<EcosystemManagedItem[]> {
    const res = await this.#request<{ items?: EcosystemManagedItem[] }>("rla/ecosystem/manage", {
      sessionId,
      kind,
      action: "list",
    });
    return Array.isArray(res.items) ? res.items : [];
  }

  async manageEcosystem(params: {
    sessionId: string;
    kind: "mcp" | "skill" | "extension";
    action: "toggle" | "install" | "connect" | "remove";
    name?: string;
    source?: string;
    transport?: string;
    enabled?: boolean;
    confirmed: boolean;
  }): Promise<{ ok: boolean; warning?: string }> {
    return this.#request("rla/ecosystem/manage", params);
  }

  async setConfigOption(request: SetSessionConfigOptionRequest): Promise<SetSessionConfigOptionResponse> {
    if (request.configId === "permission") {
      await this.#request("rla/session/set-permission-mode", {
        sessionId: request.sessionId,
        mode: String(request.value),
      });
    } else if (request.configId === "reasoning") {
      await this.#request("rla/session/set-reasoning", {
        sessionId: request.sessionId,
        value: String(request.value),
      });
    } else if (request.configId === "model") {
      await this.#request("rla/session/configure", {
        sessionId: request.sessionId,
        model: String(request.value),
        reasoning: "",
      });
    }
    const snap = await this.#request<SessionSnapshot>("rla/session/get", { sessionId: request.sessionId });
    return { configOptions: await this.#buildConfigOptions(snap) };
  }

  async historyBefore(sessionId: string, before: number, limit = 80): Promise<HistoryPage> {
    const entries = await this.#request<SessionEntry[]>("rla/session/history-before", { sessionId, before, limit });
    const events: SessionEvent[] = [];
    let oldest = 0;
    let newest = 0;
    for (const entry of entries ?? []) {
      const ev = entryToEvent(entry);
      if (ev.type === "usage" || ev.type === "permission") continue;
      events.push(ev);
      if (ev.seq > 0 && (oldest === 0 || ev.seq < oldest)) oldest = ev.seq;
      if (ev.seq > newest) newest = ev.seq;
    }
    return { events, oldest, newest, count: events.length };
  }

  close() {
    this.#closedByUser = true;
    if (this.#reconnectTimer !== undefined) window.clearTimeout(this.#reconnectTimer);
    this.#reconnectTimer = undefined;
    this.#socket?.close();
  }

  async #buildConfigOptions(snap: SessionSnapshot): Promise<SessionConfigOption[]> {
    let models: string[] = [];
    let reasoningOptions: string[] = [];
    try {
      const mRes = await this.#request<{ models?: string[] }>("rla/provider/models", {});
      models = Array.isArray(mRes.models) ? mRes.models : [];
    } catch {
      // keep empty model list on failure
    }
    try {
      const rRes = await this.#request<{ options?: string[] }>("rla/session/reasoning-options", { sessionId: snap.id });
      reasoningOptions = Array.isArray(rRes.options) ? rRes.options : [];
    } catch {
      // keep empty reasoning list on failure
    }
    if (snap.model && !models.includes(snap.model)) {
      models = [snap.model, ...models];
    }
    const permMode = snap.permissionMode || "ask";
    const options: SessionConfigOption[] = [
      {
        id: "model",
        configId: "model",
        name: "Model",
        category: "model",
        type: "select",
        currentValue: snap.model ?? "",
        options: models.map((id) => ({ value: id, name: id })),
      },
      {
        id: "permission",
        configId: "permission",
        name: "Permissions",
        category: "mode",
        type: "select",
        currentValue: permMode,
        options: [
          { value: "ask", name: "Ask" },
          { value: "yolo", name: "Yolo" },
        ],
      },
    ];
    if (reasoningOptions.length > 0 || snap.reasoning) {
      options.push({
        id: "reasoning",
        configId: "reasoning",
        name: "Reasoning",
        category: "thought_level",
        type: "select",
        currentValue: snap.reasoning ?? "",
        options: reasoningOptions.map((opt) => ({ value: opt, name: opt })),
      });
    }
    return options;
  }

  #registerPendingPermission(sessionId: string, permissionId: string, tool: string, description: string) {
    if (!permissionId) return;
    const request: RequestPermissionRequest = {
      sessionId,
      title: description || "Allow tool operation?",
      subject: {
        type: "tool_call",
        toolCall: { toolCallId: permissionId, title: description || tool || "Permission", kind: "other", rawInput: { tool } },
      },
      options: [
        { optionId: "allow", name: "Allow", kind: "allow_once" },
        { optionId: "deny", name: "Deny", kind: "reject_once" },
      ],
    };
    this.#permissionRequests.set(key(permissionId), { sessionId, permissionId, request });
    this.#emit({ type: "permission.requested", requestId: permissionId, request });
  }

  #scheduleReconnect() {
    if (this.#closedByUser || !this.#initializeRequest || this.#reconnectTimer !== undefined) return;
    const delay = Math.min(10_000, 500 * 2 ** Math.min(this.#reconnectAttempt++, 4));
    this.#reconnectTimer = window.setTimeout(() => {
      this.#reconnectTimer = undefined;
      void this.#connect()
        .then(async (socket) => {
          if (!this.#initialized && !this.#hasConnected) {
            await this.#restore(socket);
          }
          this.#reconnectAttempt = 0;
        })
        .catch(() => this.#scheduleReconnect());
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
        if (!opened) reject(new Error(`Unable to connect to rla backend at ${this.#url}`));
      });
      socket.addEventListener("close", () => {
        if (this.#socket !== socket) return;
        const error = new Error("rla backend connection closed");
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
      socket.send(JSON.stringify({ jsonrpc: "2.0", id: initializeId, method: "rla/initialize", params: this.#initializeRequest }));
      await initialized;
      this.#initialized = true;
      for (const request of this.#resumed.values()) {
        if (socket.readyState !== WebSocket.OPEN) return;
        const id = this.#nextRequestId++;
        const limit = request.replayFrom?.type === "start" ? 0 : (request.replayFrom?.limit ?? 80);
        const done = new Promise<void>((resolve, reject) => this.#pending.set(key(id), { resolve, reject }));
        socket.send(JSON.stringify({ jsonrpc: "2.0", id, method: "rla/session/subscribe", params: { sessionId: request.sessionId, limit } }));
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
    catch { this.#emit({ type: "toast", message: "Invalid rla backend message" }); return; }

    if (typeof message.method === "string") {
      if (message.method === "rla/session/event") {
        const params = record(message.params);
        const event: SessionEvent = {
          seq: typeof params.seq === "number" ? params.seq : 0,
          type: typeof params.type === "string" ? params.type : "",
          sessionId: typeof params.sessionId === "string" ? params.sessionId : undefined,
          turnId: typeof params.turnId === "string" ? params.turnId : undefined,
          messageId: typeof params.messageId === "string" ? params.messageId : undefined,
          attempt: typeof params.attempt === "number" ? params.attempt : undefined,
          status: typeof params.status === "string" ? params.status : undefined,
          text: typeof params.text === "string" ? params.text : undefined,
          data: params.data,
          role: typeof params.role === "string" ? params.role : undefined,
          timestamp: typeof params.timestamp === "string" ? params.timestamp : undefined,
        };
        if (event.type) {
          this.#emit({ type: "session.event", event });
          if (event.type === "permission" && event.sessionId) {
            const data = record(event.data);
            const permId = typeof data.id === "string" && data.id ? data.id : (event.text ?? "");
            const tool = typeof data.tool === "string" ? data.tool : "";
            const desc = typeof data.description === "string" && data.description ? data.description : (event.text ?? "Allow tool operation?");
            this.#registerPendingPermission(event.sessionId, permId, tool, desc);
          }
        }
        return;
      }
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

export const acpClient: AcpClient = new WebSocketAcpClient();
