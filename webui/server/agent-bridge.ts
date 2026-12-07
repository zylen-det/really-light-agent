import { isAbsolute, normalize, resolve } from "node:path";
import { AgentEventNormalizer } from "./agent-events";
import { rlaRoot, RlaAdapter, disposeRlaResources } from "./rla-acp";

type BridgeMethod =
  | "initialize" | "listAgents" | "listSessions" | "createSession" | "resumeSession"
  | "closeSession" | "deleteSession" | "sendPrompt" | "cancel" | "resolvePermission"
  | "submitElicitation" | "setConfigOption";
type BridgeRequest = { type: "request"; id: number; method: BridgeMethod; params?: unknown };
type BridgeSocket = { send(data: string): unknown; close(code?: number, reason?: string): void };
type PendingPermission = { sessionId: string; resolve(response: unknown): void };

const bridgeMethods = new Set<BridgeMethod>([
  "initialize", "listAgents", "listSessions", "createSession", "resumeSession", "closeSession",
  "deleteSession", "sendPrompt", "cancel", "resolvePermission", "submitElicitation", "setConfigOption",
]);
const transitionMethods = new Set<BridgeMethod>(["createSession", "resumeSession", "closeSession", "deleteSession"]);

export class AgentBridge {
  #socket?: BridgeSocket;
  #rla?: RlaAdapter;
  #rlaPromise?: Promise<RlaAdapter>;
  #initializePromise?: Promise<Record<string, unknown>>;
  #permissionRequests = new Map<string, PendingPermission>();
  #selectedSessionId?: string;
  #transitionQueue: Promise<void> = Promise.resolve();
  #sessionStates = new Map<string, "idle" | "running" | "requires_action">();
  #sessionJournal = new Map<string, unknown[]>();
  #inFlightPrompts = 0;
  #events = new AgentEventNormalizer();
  #disposed = false;

  constructor(socket: BridgeSocket) { this.#socket = socket; }
  get disposed() { return this.#disposed; }
  get attached() { return this.#socket !== undefined; }
  get activeWork() {
    return this.#inFlightPrompts > 0 || Array.from(this.#sessionStates.values()).some((state) => state !== "idle");
  }

  attachSocket(socket: BridgeSocket) {
    if (this.#disposed) throw new Error("Agent bridge is closed");
    const previous = this.#socket;
    this.#socket = socket;
    if (previous && previous !== socket) previous.close(1000, "ACP bridge reattached in another page");
  }

  detachSocket(socket: BridgeSocket) {
    if (this.#socket !== socket) return false;
    this.#socket = undefined;
    return true;
  }

  async handle(rawMessage: string | Buffer, sourceSocket: BridgeSocket = this.#socket as BridgeSocket) {
    let request: BridgeRequest;
    try {
      request = JSON.parse(String(rawMessage)) as BridgeRequest;
      if (request.type !== "request" || !Number.isSafeInteger(request.id) || !bridgeMethods.has(request.method)) {
        throw new Error("Invalid bridge request");
      }
    } catch (error) {
      this.#sendTo(sourceSocket, { type: "error", message: errorMessage(error) });
      return;
    }

    try {
      const result = transitionMethods.has(request.method)
        ? await this.#serializeTransition(() => this.#dispatch(request.method, request.params))
        : await this.#dispatch(request.method, request.params);
      this.#sendTo(sourceSocket, { type: "response", id: request.id, result });
    } catch (error) {
      this.#event(this.#events.error(error, this.#errorContext(request)));
      this.#sendTo(sourceSocket, { type: "error", id: request.id, message: errorMessage(error) });
    }
  }

  dispose() {
    if (this.#disposed) return;
    this.#disposed = true;
    for (const pending of this.#permissionRequests.values()) pending.resolve({ outcome: { optionId: "deny" } });
    this.#permissionRequests.clear();
    this.#rla?.close();
    this.#socket = undefined;
    this.#sessionJournal.clear();
    this.#sessionStates.clear();
  }

  async #dispatch(method: BridgeMethod, rawParams: unknown): Promise<unknown> {
    const params = record(rawParams);
    switch (method) {
      case "initialize": {
        const response = await this.#initialize();
        return {
          ...response,
          protocolVersion: 2,
          info: { name: "really-light-agent", title: "rla", version: "0.1.0" },
          capabilities: { session: { list: {}, resume: {}, close: {}, delete: {}, options: {} } },
        };
      }
      case "listAgents":
        return { agents: [{ id: "rla", name: "rla", description: "rla ACP v2 agent" }] };
      case "listSessions":
        return this.#listSessions();
      case "createSession": {
        const cwd = absolutePath(params.cwd, "cwd");
        const response = await (await this.#ready()).newSession(cwd);
        const sessionId = stringParam(response.sessionId, "sessionId");
        this.#selectedSessionId = sessionId;
        this.#sessionStates.set(sessionId, "idle");
        this.#sessionJournal.delete(sessionId);
        this.#event({ type: "sessions.changed", response: await this.#listSessions() });
        return response;
      }
      case "resumeSession": {
        const sessionId = stringParam(params.sessionId, "sessionId");
        absolutePath(params.cwd, "cwd");
        this.#selectedSessionId = sessionId;
        if (this.#sessionStates.get(sessionId) !== "idle" && this.#sessionJournal.has(sessionId)) {
          this.#replaySessionJournal(sessionId);
          return { sessionId, configOptions: [] };
        }
        this.#sessionJournal.delete(sessionId);
        return (await this.#ready()).loadSession(sessionId);
      }
      case "closeSession": {
        const sessionId = stringParam(params.sessionId, "sessionId");
        await (await this.#ready()).closeSession(sessionId);
        this.#sessionStates.delete(sessionId);
        this.#sessionJournal.delete(sessionId);
        if (this.#selectedSessionId === sessionId) this.#selectedSessionId = undefined;
        return null;
      }
      case "deleteSession": {
        const sessionId = stringParam(params.sessionId, "sessionId");
        await (await this.#ready()).deleteSession(sessionId);
        this.#sessionStates.delete(sessionId);
        this.#sessionJournal.delete(sessionId);
        if (this.#selectedSessionId === sessionId) this.#selectedSessionId = undefined;
        const sessions = await this.#listSessions();
        this.#event({ type: "sessions.changed", response: sessions });
        return sessions;
      }
      case "sendPrompt": {
        const sessionId = stringParam(params.sessionId, "sessionId");
        const prompt = Array.isArray(params.prompt) ? params.prompt : [];
        this.#selectedSessionId = sessionId;
        this.#inFlightPrompts += 1;
        try { await (await this.#ready()).prompt(sessionId, prompt); }
        finally { this.#inFlightPrompts -= 1; }
        return null;
      }
      case "cancel":
        await (await this.#ready()).cancel(stringParam(params.sessionId, "sessionId"));
        return null;
      case "resolvePermission": {
        const requestId = stringParam(params.requestId, "requestId");
        const pending = this.#permissionRequests.get(requestId);
        if (!pending) throw new Error(`Unknown permission request ${requestId}`);
        this.#permissionRequests.delete(requestId);
        const outcome = record(record(params.response).outcome);
        const optionId = typeof outcome.optionId === "string" ? outcome.optionId : "deny";
        pending.resolve({ outcome: { optionId } });
        this.#event({ type: "permission.resolved", requestId, response: params.response }, pending.sessionId);
        this.#sessionStates.set(pending.sessionId, "running");
        return null;
      }
      case "submitElicitation":
        throw new Error("rla does not advertise elicitation for this project");
      case "setConfigOption": {
        const sessionId = stringParam(params.sessionId, "sessionId");
        const response = await (await this.#ready()).resolveConfig(
          sessionId,
          stringParam(params.configId, "configId"),
          stringParam(params.type, "type"),
          params.value,
        );
        return { ...response, configOptions: response.configOptions ?? [] };
      }
    }
  }

  async #initialize() {
    this.#initializePromise ??= this.#ready().then(async (adapter) => (await adapter.initialize()) ?? {});
    return this.#initializePromise;
  }

  async #ready() {
    if (this.#rla) return this.#rla;
    this.#rlaPromise ??= RlaAdapter.connect({
      update: (sessionId, update) => this.#onUpdate(sessionId, update),
      requestPermission: (id, params) => this.#requestPermission(id, params),
      closed: (message) => this.#onClosed(message),
    });
    this.#rla = await this.#rlaPromise;
    return this.#rla;
  }

  async #listSessions() {
    const result = await (await this.#ready()).listSessions();
    const sessions = (result.sessions ?? []).map((value) => {
      const session = record(value);
      return {
        sessionId: stringParam(session.sessionId, "sessionId"),
        cwd: typeof session.cwd === "string" ? session.cwd : rlaRoot,
        model: typeof session.model === "string" ? session.model : undefined,
        reasoningEffort: typeof session.reasoningEffort === "string" ? session.reasoningEffort : undefined,
        title: typeof session.title === "string" && session.title ? session.title : "Untitled session",
        updatedAt: typeof session.updatedAt === "string" ? session.updatedAt : new Date().toISOString(),
        agentId: "rla",
        agentName: "rla",
      };
    });
    sessions.sort((left, right) => {
      const leftTime = Date.parse(left.updatedAt);
      const rightTime = Date.parse(right.updatedAt);
      if (Number.isFinite(leftTime) && Number.isFinite(rightTime) && leftTime !== rightTime) {
        return rightTime - leftTime;
      }
      return left.sessionId.localeCompare(right.sessionId);
    });
    return { sessions };
  }

  async #requestPermission(_rpcId: number, rawParams: unknown) {
    const params = record(rawParams);
    const sessionId = stringParam(params.sessionId, "sessionId");
    const rawToolCall = record(params.toolCall);
    const options = Array.isArray(params.options) ? params.options : [
      { optionId: "allow", name: "Allow", kind: "allow_once" },
      { optionId: "deny", name: "Deny", kind: "reject_once" },
    ];
    const requestId = crypto.randomUUID();
    const request = {
      sessionId,
      title: typeof params.title === "string" ? params.title : "Allow tool operation?",
      subject: { type: "tool_call", toolCall: rawToolCall },
      options,
    };
    return new Promise((resolveResponse) => {
      this.#permissionRequests.set(requestId, { sessionId, resolve: resolveResponse });
      this.#sessionStates.set(sessionId, "requires_action");
      this.#event({ type: "permission.requested", requestId, request }, sessionId);
    });
  }

  #onUpdate(sessionId: string, update: Record<string, unknown>) {
    this.#event({ type: "session.update", notification: { sessionId, update: normalizeUpdate(update) } });
    if (update.sessionUpdate === "state_update" && update.state === "idle") {
      void this.#listSessions().then((response) => this.#event({ type: "sessions.changed", response })).catch(() => {});
    }
  }

  #onClosed(message: string) {
    if (this.#disposed) return;
    this.#event(this.#events.error(new Error(message), {
      sessionId: this.#selectedSessionId,
      source: "rla-acp",
      phase: "process",
      kind: "connection",
    }));
  }

  #replaySessionJournal(sessionId: string) {
    for (const event of this.#sessionJournal.get(sessionId) ?? []) this.#send({ type: "event", event });
  }

  async #serializeTransition<T>(operation: () => Promise<T>) {
    const previous = this.#transitionQueue;
    let release!: () => void;
    this.#transitionQueue = new Promise<void>((resolveRelease) => { release = resolveRelease; });
    await previous;
    try { return await operation(); } finally { release(); }
  }

  #errorContext(request: BridgeRequest) {
    const params = record(request.params);
    return {
      sessionId: typeof params.sessionId === "string" ? params.sessionId : undefined,
      source: "rla-acp" as const,
      phase: request.method === "initialize" ? "initialize" as const
        : request.method === "sendPrompt" ? "prompt" as const
          : request.method === "setConfigOption" ? "config" as const : "session" as const,
    };
  }

  #event(event: unknown, sessionIdOverride?: string) {
    const sessionId = sessionIdOverride ?? eventSessionId(event);
    if (sessionId) {
      const state = eventSessionState(event);
      if (state) this.#sessionStates.set(sessionId, state);
      const journal = this.#sessionJournal.get(sessionId) ?? [];
      journal.push(event);
      if (journal.length > 10_000) journal.splice(0, journal.length - 10_000);
      this.#sessionJournal.set(sessionId, journal);
    }
    this.#send({ type: "event", event });
  }

  #send(message: unknown) { if (!this.#disposed && this.#socket) this.#sendTo(this.#socket, message); }
  #sendTo(socket: BridgeSocket | undefined, message: unknown) {
    if (!this.#disposed && socket && this.#socket === socket) {
      try { socket.send(JSON.stringify(message)); } catch { /* websocket close will detach the bridge */ }
    }
  }
}

export async function disposeAgentBridgeResources() { await disposeRlaResources(); }

function normalizeUpdate(update: Record<string, unknown>) {
  if (update.sessionUpdate === "tool_start" || update.sessionUpdate === "tool_input") {
    const data = record(update.data);
    const toolCallId = typeof data.id === "string" ? data.id : typeof data.toolCallId === "string" ? data.toolCallId : undefined;
    if (!toolCallId) return update as Record<string, unknown> & { sessionUpdate: string };
    return {
      ...update,
      sessionUpdate: "tool_call_update",
      toolCallId,
      title: typeof data.name === "string" ? data.name : update.text,
      rawInput: data.input,
      status: "in_progress",
    };
  }
  if (update.sessionUpdate === "tool_end") {
    const envelope = record(update.data);
    const data = record(envelope.data);
    const result = record(data.result);
    const toolCallId = typeof data.tool_call_id === "string"
      ? data.tool_call_id
      : typeof data.toolCallId === "string"
        ? data.toolCallId
        : typeof data.id === "string" ? data.id : undefined;
    if (!toolCallId) return update as Record<string, unknown> & { sessionUpdate: string };
    const resultData = record(result.data);
    const failed = result.type === "error";
    const text = failed
      ? typeof resultData.error === "string" ? resultData.error : ""
      : typeof resultData.text === "string" ? resultData.text : "";
    return {
      ...update,
      sessionUpdate: "tool_call_update",
      toolCallId,
      title: typeof data.tool_name === "string" ? data.tool_name : undefined,
      status: failed ? "failed" : "completed",
      content: text ? [{ type: "content", content: { type: "text", text } }] : undefined,
    };
  }
  return update as Record<string, unknown> & { sessionUpdate: string };
}

function eventSessionId(value: unknown) {
  const event = record(value);
  if (event.type === "session.update") return typeof record(event.notification).sessionId === "string" ? record(event.notification).sessionId : undefined;
  if (event.type === "agent.error") return typeof record(event.error).sessionId === "string" ? record(event.error).sessionId : undefined;
  if (event.type === "permission.requested") return typeof record(event.request).sessionId === "string" ? record(event.request).sessionId : undefined;
  return undefined;
}

function eventSessionState(value: unknown) {
  const event = record(value);
  if (event.type !== "session.update") return undefined;
  const update = record(record(event.notification).update);
  const state = update.state;
  return state === "idle" || state === "running" || state === "requires_action" ? state : undefined;
}

function absolutePath(value: unknown, name: string) {
  const path = stringParam(value, name);
  if (!isAbsolute(path)) throw new Error(`${name} must be an absolute path`);
  return normalize(resolve(path));
}

function stringParam(value: unknown, name: string) {
  if (typeof value !== "string" || !value) throw new Error(`${name} must be a non-empty string`);
  return value;
}

function record(value: unknown): Record<string, any> {
  return value !== null && typeof value === "object" && !Array.isArray(value) ? value as Record<string, any> : {};
}

function errorMessage(error: unknown) { return error instanceof Error ? error.message : String(error); }
