import {
  demoConfigOptions,
  demoSessions,
  demoUsage,
} from "../data/demo";
import { createClientId } from "../lib/client-id";
import type {
  AcpClient,
  AcpEvent,
  AcpEventListener,
  CreateElicitationResponse,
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
  SessionConfigOption,
  SessionEvent,
  SessionInfo,
  SetSessionConfigOptionRequest,
  SetSessionConfigOptionResponse,
} from "../types/acp";

const sleep = (milliseconds: number) => new Promise<void>((resolve) => window.setTimeout(resolve, milliseconds));

export class MockAcpClient implements AcpClient {
  readonly #listeners = new Set<AcpEventListener>();
  #sessions: SessionInfo[] = structuredClone(demoSessions);
  #configOptions: SessionConfigOption[] = structuredClone(demoConfigOptions);
  #streamGeneration = 0;
  #seq = 1;
  #activeSessionId = "auth";

  subscribe(listener: AcpEventListener) {
    this.#listeners.add(listener);
    return () => this.#listeners.delete(listener);
  }

  #emit(event: AcpEvent) {
    for (const listener of this.#listeners) listener(event);
  }

  #event(sessionId: string, partial: Omit<SessionEvent, "seq" | "sessionId">) {
    this.#emit({
      type: "session.event",
      event: { seq: this.#seq++, sessionId, ...partial },
    });
  }

  async initialize(_request: InitializeRequest): Promise<InitializeResponse> {
    this.#emit({ type: "connection.changed", state: "connecting" });
    await sleep(60);
    this.#emit({ type: "connection.changed", state: "ready" });
    return {
      protocolVersion: 1,
      info: { name: "mock-rla-daemon", version: "0.1.0" },
      capabilities: { prompts: true, streaming: true },
    };
  }

  async listAgents() {
    return { agents: [{ id: "rla" as const, name: "rla", description: "rla mock daemon" }] };
  }

  async listSessions(request: ListSessionsRequest = {}): Promise<ListSessionsResponse> {
    const sessions = request.cwd
      ? this.#sessions.filter((session) => session.cwd === request.cwd)
      : this.#sessions;
    return { sessions: structuredClone(sessions) };
  }

  async createSession(request: NewSessionRequest): Promise<NewSessionResponse> {
    const session: SessionInfo = {
      sessionId: createClientId(),
      cwd: request.cwd,
      title: "New session",
      updatedAt: new Date().toISOString(),
      agentId: "rla",
      agentName: "rla",
    };
    this.#sessions = [session, ...this.#sessions];
    this.#activeSessionId = session.sessionId;
    this.#emit({ type: "sessions.changed", response: await this.listSessions() });
    return { sessionId: session.sessionId, configOptions: structuredClone(this.#configOptions) };
  }

  async resumeSession(request: ResumeSessionRequest): Promise<ResumeSessionResponse> {
    this.#activeSessionId = request.sessionId;
    await sleep(30);
    return {
      sessionId: request.sessionId,
      cwd: request.cwd,
      configOptions: structuredClone(this.#configOptions),
    };
  }

  async closeSession(): Promise<void> {}

  async deleteSession(request: { sessionId: string }): Promise<ListSessionsResponse> {
    this.#sessions = this.#sessions.filter((s) => s.sessionId !== request.sessionId);
    const listed = await this.listSessions();
    this.#emit({ type: "sessions.changed", response: listed });
    return listed;
  }

  async sendPrompt(request: PromptRequest): Promise<void> {
    const generation = ++this.#streamGeneration;
    const text = request.prompt
      .filter((b): b is { type: "text"; text: string } => b.type === "text")
      .map((b) => b.text)
      .join("\n");
    const turnId = createClientId();
    const messageId = `${turnId}:s0`;
    this.#event(request.sessionId, { type: "message", role: "user", turnId, text });
    this.#event(request.sessionId, { type: "message_start", turnId, messageId, attempt: 1, status: "streaming" });
    await sleep(40);
    if (generation !== this.#streamGeneration) return;
    this.#event(request.sessionId, { type: "delta", turnId, messageId, attempt: 1, text: `Mock reply to: ${text}` });
    this.#event(request.sessionId, { type: "message_end", turnId, messageId, attempt: 1, status: "complete" });
    this.#event(request.sessionId, { type: "usage", data: { context_used: demoUsage.used, context_max: demoUsage.size } });
    this.#event(request.sessionId, { type: "turn_end", turnId, text: "completed" });
  }

  async cancel(sessionId: string): Promise<void> {
    this.#streamGeneration++;
    this.#event(sessionId || this.#activeSessionId, { type: "turn_end", text: "cancelled" });
  }

  async resolvePermission(requestId: RequestId, response: RequestPermissionResponse): Promise<void> {
    this.#emit({ type: "permission.resolved", requestId, response });
  }

  async submitElicitation(requestId: RequestId, response: CreateElicitationResponse): Promise<void> {
    this.#emit({ type: "elicitation.resolved", requestId, response });
  }

  async setConfigOption(request: SetSessionConfigOptionRequest): Promise<SetSessionConfigOptionResponse> {
    this.#configOptions = this.#configOptions.map((opt) => {
      if (opt.configId !== request.configId) return opt;
      return opt.type === "boolean"
        ? { ...opt, currentValue: Boolean(request.value) }
        : { ...opt, currentValue: String(request.value) };
    });
    return { configOptions: structuredClone(this.#configOptions) };
  }
}

export const acpClient: AcpClient = new MockAcpClient();
