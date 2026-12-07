import type {
  AcpClient,
  AcpEvent,
  AcpEventListener,
  AgentInfo,
  CreateElicitationResponse,
  DeleteSessionRequest,
  InitializeRequest,
  InitializeResponse,
  ListSessionsRequest,
  ListSessionsResponse,
  NewSessionRequest,
  NewSessionResponse,
  PromptRequest,
  RequestId,
  RequestPermissionResponse,
  ResumeSessionRequest,
  ResumeSessionResponse,
  SetSessionConfigOptionRequest,
  SetSessionConfigOptionResponse,
} from "../types/acp";

type BridgeMethod =
  | "initialize"
  | "listAgents"
  | "listSessions"
  | "createSession"
  | "resumeSession"
  | "closeSession"
  | "deleteSession"
  | "sendPrompt"
  | "cancel"
  | "resolvePermission"
  | "submitElicitation"
  | "setConfigOption";

type BridgeRequest = {
  type: "request";
  id: number;
  method: BridgeMethod;
  params?: unknown;
};

type BridgeMessage =
  | { type: "response"; id: number; result: unknown }
  | { type: "error"; id?: number; message: string }
  | { type: "event"; event: AcpEvent };

type PendingRequest = {
  resolve(value: unknown): void;
  reject(reason: Error): void;
};

const createBridgeClientId = () => {
  const bytes = new Uint8Array(16);
  globalThis.crypto.getRandomValues(bytes);
  return `bridge_${Array.from(bytes, (byte) => byte.toString(16).padStart(2, "0")).join("")}`;
};

const bridgeClientId = () => {
  const storageKey = "acp-webui-bridge-client-id";
  try {
    const existing = window.localStorage.getItem(storageKey);
    if (existing && /^[A-Za-z0-9_-]{16,128}$/.test(existing)) return existing;
    const created = createBridgeClientId();
    window.localStorage.setItem(storageKey, created);
    return created;
  } catch {
    return createBridgeClientId();
  }
};

const defaultWebSocketUrl = () => {
  const configured = import.meta.env.VITE_ACP_WS_URL;
  const url = configured ? new URL(configured, window.location.href) : new URL("/acp", window.location.href);
  if (!configured) url.protocol = window.location.protocol === "https:" ? "wss:" : "ws:";
  url.searchParams.set("clientId", bridgeClientId());
  return url.toString();
};

export class WebSocketAcpClient implements AcpClient {
  readonly #listeners = new Set<AcpEventListener>();
  readonly #pending = new Map<number, PendingRequest>();
  readonly #url: string;
  #socket?: WebSocket;
  #connecting?: Promise<WebSocket>;
  #initialized = false;
  #nextRequestId = 1;

  constructor(url = defaultWebSocketUrl()) {
    this.#url = url;
  }

  subscribe(listener: AcpEventListener) {
    this.#listeners.add(listener);
    return () => this.#listeners.delete(listener);
  }

  async initialize(request: InitializeRequest): Promise<InitializeResponse> {
    this.#emit({ type: "connection.changed", state: "connecting" });
    const response = await this.#request<InitializeResponse>("initialize", request);
    this.#initialized = true;
    this.#emit({ type: "connection.changed", state: "ready" });
    return response;
  }

  listAgents(): Promise<{ agents: AgentInfo[] }> {
    return this.#request("listAgents");
  }

  listSessions(request: ListSessionsRequest = {}): Promise<ListSessionsResponse> {
    return this.#request("listSessions", request);
  }

  createSession(request: NewSessionRequest): Promise<NewSessionResponse> {
    return this.#request("createSession", request);
  }

  resumeSession(request: ResumeSessionRequest): Promise<ResumeSessionResponse> {
    return this.#request("resumeSession", request);
  }

  async closeSession(request: { sessionId: string }): Promise<void> {
    await this.#request("closeSession", request);
  }

  deleteSession(request: DeleteSessionRequest): Promise<ListSessionsResponse> {
    return this.#request("deleteSession", request);
  }

  async sendPrompt(request: PromptRequest): Promise<void> {
    await this.#request("sendPrompt", request);
  }

  async cancel(sessionId: string): Promise<void> {
    await this.#request("cancel", { sessionId });
  }

  async resolvePermission(requestId: RequestId, response: RequestPermissionResponse): Promise<void> {
    await this.#request("resolvePermission", { requestId, response });
  }

  async submitElicitation(requestId: RequestId, response: CreateElicitationResponse): Promise<void> {
    await this.#request("submitElicitation", { requestId, response });
  }

  setConfigOption(request: SetSessionConfigOptionRequest): Promise<SetSessionConfigOptionResponse> {
    return this.#request("setConfigOption", request);
  }

  #emit(event: AcpEvent) {
    for (const listener of this.#listeners) listener(event);
  }

  async #request<Response>(method: BridgeMethod, params?: unknown): Promise<Response> {
    const socket = await this.#connect();
    const id = this.#nextRequestId++;
    const message: BridgeRequest = { type: "request", id, method, params };
    return new Promise<Response>((resolve, reject) => {
      this.#pending.set(id, {
        resolve: (value) => resolve(value as Response),
        reject,
      });
      socket.send(JSON.stringify(message));
    });
  }

  #connect(): Promise<WebSocket> {
    if (this.#socket?.readyState === WebSocket.OPEN) return Promise.resolve(this.#socket);
    if (this.#connecting) return this.#connecting;

    this.#connecting = new Promise<WebSocket>((resolve, reject) => {
      const socket = new WebSocket(this.#url);
      this.#socket = socket;
      socket.addEventListener("open", () => {
        if (this.#initialized) this.#emit({ type: "connection.changed", state: "ready" });
        resolve(socket);
      }, { once: true });
      socket.addEventListener("message", (event) => this.#handleMessage(event.data));
      socket.addEventListener("error", () => {
        if (socket.readyState !== WebSocket.OPEN) reject(new Error(`Unable to connect to ACP backend at ${this.#url}`));
      });
      socket.addEventListener("close", () => {
        const error = new Error("ACP backend connection closed");
        for (const pending of this.#pending.values()) pending.reject(error);
        this.#pending.clear();
        this.#socket = undefined;
        this.#connecting = undefined;
        this.#emit({ type: "connection.changed", state: "disconnected" });
      });
    }).finally(() => {
      this.#connecting = undefined;
    });

    return this.#connecting;
  }

  #handleMessage(data: unknown) {
    try {
      const message = JSON.parse(String(data)) as BridgeMessage;
      if (message.type === "event") {
        this.#emit(message.event);
        return;
      }
      if (message.type === "response") {
        const pending = this.#pending.get(message.id);
        if (!pending) return;
        this.#pending.delete(message.id);
        pending.resolve(message.result);
        return;
      }
      const error = new Error(message.message);
      this.#emit({ type: "toast", message: message.message });
      if (message.id !== undefined) {
        const pending = this.#pending.get(message.id);
        if (pending) {
          this.#pending.delete(message.id);
          pending.reject(error);
          return;
        }
      }
    } catch (error) {
      this.#emit({ type: "toast", message: error instanceof Error ? error.message : "Invalid ACP backend message" });
    }
  }
}

export const acpClient: AcpClient = new WebSocketAcpClient();
