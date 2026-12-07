import {
  demoConfigOptions,
  demoPermissionRequest,
  demoSessions,
  demoUsage,
  initialPlanEntries,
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
  PlanEntry,
  PromptRequest,
  RequestId,
  RequestPermissionResponse,
  ResumeSessionRequest,
  ResumeSessionResponse,
  SessionConfigOption,
  SessionInfo,
  SessionUpdate,
  SetSessionConfigOptionRequest,
  SetSessionConfigOptionResponse,
} from "../types/acp";

const sleep = (milliseconds: number) => new Promise<void>((resolve) => window.setTimeout(resolve, milliseconds));
const encodeBase64 = (value: string) => {
  const bytes = new TextEncoder().encode(value);
  let binary = "";
  for (const byte of bytes) binary += String.fromCharCode(byte);
  return window.btoa(binary);
};

const completedPlanEntries: PlanEntry[] = initialPlanEntries.map((entry) => ({ ...entry, status: "completed" }));

export class MockAcpClient implements AcpClient {
  readonly #listeners = new Set<AcpEventListener>();
  #sessions: SessionInfo[] = structuredClone(demoSessions);
  #configOptions: SessionConfigOption[] = structuredClone(demoConfigOptions);
  #streamGeneration = 0;
  #workflowGeneration = 0;
  #activeSessionId = "auth";
  #sessionOpen = true;
  #pendingPermissionId: RequestId | undefined;
  readonly #permissionSessions = new Map<RequestId, string>();
  #pendingElicitationId: RequestId | undefined;
  readonly #elicitationSessions = new Map<RequestId, string>();
  #clientSupportsFormElicitation = false;

  subscribe(listener: AcpEventListener) {
    this.#listeners.add(listener);
    return () => this.#listeners.delete(listener);
  }

  #emit(event: AcpEvent) {
    for (const listener of this.#listeners) listener(event);
  }

  #update(sessionId: string, update: SessionUpdate) {
    this.#emit({ type: "session.update", notification: { sessionId, update } });
  }

  async initialize(request: InitializeRequest): Promise<InitializeResponse> {
    this.#emit({ type: "connection.changed", state: "connecting" });
    await sleep(180);
    this.#clientSupportsFormElicitation = request.capabilities?.elicitation?.form != null;
    this.#emit({ type: "connection.changed", state: "ready" });
    return {
      protocolVersion: 2,
      info: { name: "mock-acp-agent", title: "Mock ACP Agent", version: "0.1.0" },
      capabilities: { session: {} },
      authMethods: [],
    };
  }

  async listAgents() {
    return { agents: [
      { id: "opencode" as const, name: "OpenCode", description: "OpenCode ACP agent" },
      { id: "pi" as const, name: "Pi", description: "Pi coding agent RPC" },
    ] };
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
      agentId: request.agentId,
      agentName: request.agentId === "pi" ? "Pi" : "OpenCode",
      additionalDirectories: request.additionalDirectories,
      updatedAt: new Date().toISOString(),
    };
    this.#sessions = [session, ...this.#sessions];
    this.#activeSessionId = session.sessionId;
    this.#sessionOpen = true;
    this.#emit({ type: "sessions.changed", response: { sessions: structuredClone(this.#sessions) } });
    this.#emit({ type: "toast", message: "session/new · created" });
    return { sessionId: session.sessionId, configOptions: structuredClone(this.#configOptions) };
  }

  async resumeSession(request: ResumeSessionRequest): Promise<ResumeSessionResponse> {
    this.#activeSessionId = request.sessionId;
    this.#sessionOpen = true;
    if (request.replayFrom?.type === "start" && request.sessionId === "auth") this.#replayDemo(request.sessionId);
    this.#emit({ type: "toast", message: request.replayFrom ? "session/resume · history replayed" : "session/resume" });
    return { configOptions: structuredClone(this.#configOptions) };
  }

  async closeSession(request: { sessionId: string }): Promise<void> {
    if (request.sessionId === this.#activeSessionId) {
      await this.cancel(request.sessionId);
      this.#sessionOpen = false;
    }
    this.#emit({ type: "toast", message: "session/close complete" });
  }

  async deleteSession(request: { sessionId: string }): Promise<ListSessionsResponse> {
    this.#sessions = this.#sessions.filter((session) => session.sessionId !== request.sessionId);
    this.#emit({ type: "sessions.changed", response: { sessions: structuredClone(this.#sessions) } });
    return { sessions: structuredClone(this.#sessions) };
  }

  async sendPrompt(request: PromptRequest): Promise<void> {
    if (!this.#sessionOpen || request.sessionId !== this.#activeSessionId) throw new Error("Session is not active");
    const generation = ++this.#streamGeneration;
    const userMessageId = createClientId();
    const assistantMessageId = createClientId();
    this.#activeSessionId = request.sessionId;

    this.#update(request.sessionId, {
      sessionUpdate: "user_message",
      messageId: userMessageId,
      content: request.prompt,
    });
    this.#update(request.sessionId, { sessionUpdate: "state_update", state: "running" });

    const response = "這是一個由標準 ACP v2 agent_message_chunk 更新驅動的前端 demo。";
    for (const character of response) {
      await sleep(18 + Math.random() * 18);
      if (generation !== this.#streamGeneration) return;
      this.#update(request.sessionId, {
        sessionUpdate: "agent_message_chunk",
        messageId: assistantMessageId,
        content: { type: "text", text: character },
      });
    }
    this.#update(request.sessionId, {
      sessionUpdate: "state_update",
      state: "idle",
      stopReason: "end_turn",
    });
  }

  async cancel(sessionId: string): Promise<void> {
    this.#streamGeneration += 1;
    this.#workflowGeneration += 1;
    if (this.#pendingPermissionId !== undefined) {
      const response: RequestPermissionResponse = { outcome: { outcome: "cancelled" } };
      this.#emit({ type: "permission.resolved", requestId: this.#pendingPermissionId, response });
      this.#permissionSessions.delete(this.#pendingPermissionId);
      this.#pendingPermissionId = undefined;
    }
    if (this.#pendingElicitationId !== undefined) {
      const response: CreateElicitationResponse = { action: "cancel" };
      this.#emit({ type: "elicitation.resolved", requestId: this.#pendingElicitationId, response });
      this.#elicitationSessions.delete(this.#pendingElicitationId);
      this.#pendingElicitationId = undefined;
    }
    this.#update(sessionId, { sessionUpdate: "state_update", state: "idle", stopReason: "cancelled" });
    this.#emit({ type: "toast", message: "session/cancel" });
  }

  async resolvePermission(requestId: RequestId, response: RequestPermissionResponse): Promise<void> {
    if (!this.#sessionOpen) return;
    const sessionId = this.#permissionSessions.get(requestId);
    if (!sessionId) return;
    this.#emit({ type: "permission.resolved", requestId, response });
    this.#permissionSessions.delete(requestId);
    this.#pendingPermissionId = undefined;

    if (response.outcome.outcome !== "selected" || response.outcome.optionId !== "allow-once") {
      this.#update(sessionId, {
        sessionUpdate: "tool_call_update",
        toolCallId: "edit-auth",
        status: "cancelled",
      });
      this.#update(sessionId, { sessionUpdate: "state_update", state: "idle", stopReason: "end_turn" });
      return;
    }

    const generation = ++this.#workflowGeneration;
    this.#emit({ type: "toast", message: "Permission allowed once" });
    this.#update(sessionId, { sessionUpdate: "state_update", state: "running" });
    this.#update(sessionId, {
      sessionUpdate: "tool_call_update",
      toolCallId: "edit-auth",
      status: "in_progress",
    });
    await sleep(650);
    if (generation !== this.#workflowGeneration) return;

    this.#update(sessionId, {
      sessionUpdate: "tool_call_update",
      toolCallId: "edit-auth",
      status: "completed",
      content: [{
        type: "diff",
        changes: [{
          operation: "modify",
          path: "/workspace/acp-mobile/src/lib/auth.ts",
          fileType: "text",
          mimeType: "text/typescript",
        }],
        patch: {
          format: "git_patch",
          text: "diff --git /workspace/acp-mobile/src/lib/auth.ts /workspace/acp-mobile/src/lib/auth.ts\n--- /workspace/acp-mobile/src/lib/auth.ts\n+++ /workspace/acp-mobile/src/lib/auth.ts\n@@ -1,4 +1,8 @@\n+let refreshPromise: Promise<string> | null = null\n+\n export function refreshSession() {\n-  return api.post(\"/auth/refresh\")\n+  if (!refreshPromise) refreshPromise = api.post(\"/auth/refresh\")\n+    .finally(() => { refreshPromise = null })\n+  return refreshPromise\n }",
        },
      }],
    });

    this.#update(sessionId, {
      sessionUpdate: "tool_call_update",
      toolCallId: "run-auth-tests",
      title: "Run auth tests",
      kind: "execute",
      status: "in_progress",
      content: [{ type: "terminal", terminalId: "auth-tests" }],
    });
    this.#update(sessionId, {
      sessionUpdate: "terminal_update",
      terminalId: "auth-tests",
      command: "pnpm test auth",
      cwd: "/workspace/acp-mobile",
      output: { data: encodeBase64("RUN v3.2.1 /workspace/acp-mobile\n") },
    });

    const chunks = [
      "✓ tests/auth.test.ts (12 tests) 218ms\n",
      "Test Files  1 passed (1)\n",
      "Tests  12 passed (12)\n",
      "Duration  1.84s\n",
    ];
    for (const chunk of chunks) {
      await sleep(360);
      if (generation !== this.#workflowGeneration) return;
      this.#update(sessionId, {
        sessionUpdate: "terminal_output_chunk",
        terminalId: "auth-tests",
        data: encodeBase64(chunk),
      });
    }
    this.#update(sessionId, {
      sessionUpdate: "terminal_update",
      terminalId: "auth-tests",
      exitStatus: { exitCode: 0 },
    });
    this.#update(sessionId, {
      sessionUpdate: "tool_call_update",
      toolCallId: "run-auth-tests",
      status: "completed",
    });
    this.#update(sessionId, {
      sessionUpdate: "plan_update",
      plan: { type: "items", planId: "auth-plan", entries: completedPlanEntries },
    });
    this.#update(sessionId, {
      sessionUpdate: "agent_message",
      messageId: "result-message",
      content: [
        { type: "text", text: "修改完成，測試通過。現在同一時間只會存在一個 refresh request。" },
        {
          type: "resource_link",
          uri: "file:///workspace/acp-mobile/tests/auth.test.ts",
          name: "auth.test.ts",
          title: "12 tests passed",
          mimeType: "text/typescript",
        },
      ],
    });

    if (this.#clientSupportsFormElicitation) {
      this.#pendingElicitationId = "next-step";
      this.#elicitationSessions.set(this.#pendingElicitationId, sessionId);
      this.#emit({
        type: "elicitation.requested",
        requestId: this.#pendingElicitationId,
        request: {
          sessionId,
          mode: "form",
          message: "下一步要做什麼？",
          requestedSchema: {
            type: "object",
            properties: {
              nextStep: { type: "string", enum: ["Review", "Commit", "Stop"] },
            },
            required: ["nextStep"],
          },
        },
      });
      this.#update(sessionId, { sessionUpdate: "state_update", state: "requires_action" });
    } else {
      this.#update(sessionId, { sessionUpdate: "state_update", state: "idle", stopReason: "end_turn" });
    }
  }

  async submitElicitation(requestId: RequestId, response: CreateElicitationResponse): Promise<void> {
    if (!this.#sessionOpen) return;
    const sessionId = this.#elicitationSessions.get(requestId);
    if (!sessionId) return;
    this.#emit({ type: "elicitation.resolved", requestId, response });
    this.#elicitationSessions.delete(requestId);
    this.#pendingElicitationId = undefined;
    this.#update(sessionId, { sessionUpdate: "state_update", state: "idle", stopReason: "end_turn" });
    this.#emit({ type: "toast", message: `elicitation/create · ${response.action}` });
  }

  async setConfigOption(request: SetSessionConfigOptionRequest): Promise<SetSessionConfigOptionResponse> {
    this.#configOptions = this.#configOptions.map((option) => {
      if (option.configId !== request.configId) return option;
      if (option.type === "select" && request.type === "id") return { ...option, currentValue: request.value };
      if (option.type === "boolean" && request.type === "boolean") return { ...option, currentValue: request.value };
      return option;
    });
    this.#update(request.sessionId, {
      sessionUpdate: "config_option_update",
      configOptions: structuredClone(this.#configOptions),
    });
    return { configOptions: structuredClone(this.#configOptions) };
  }

  #replayDemo(sessionId: string) {
    this.#update(sessionId, {
      sessionUpdate: "config_option_update",
      configOptions: structuredClone(this.#configOptions),
    });
    this.#update(sessionId, { sessionUpdate: "usage_update", ...demoUsage });
    this.#update(sessionId, {
      sessionUpdate: "user_message",
      messageId: "request-message",
      content: [
        {
          type: "resource_link",
          uri: "file:///workspace/acp-mobile/src/lib/auth.ts",
          name: "auth.ts",
          mimeType: "text/typescript",
          size: 4_200,
        },
        { type: "text", text: "檢查登入流程，修掉最明顯的 race condition，跑測試確認。需要改檔時先讓我看。" },
      ],
    });
    this.#update(sessionId, {
      sessionUpdate: "agent_message",
      messageId: "analysis-message",
      content: [{ type: "text", text: "我會先追 401 interceptor 和 refresh token 寫入點，再確認多分頁同時失效時的行為。" }],
    });
    this.#update(sessionId, {
      sessionUpdate: "plan_update",
      plan: { type: "items", planId: "auth-plan", entries: structuredClone(initialPlanEntries) },
    });
    this.#update(sessionId, {
      sessionUpdate: "agent_thought",
      messageId: "auth-thought",
      content: [{ type: "text", text: "401 interceptor 沒有 shared promise。兩個 request 同時收到 401 時會各自 refresh。" }],
    });
    this.#update(sessionId, {
      sessionUpdate: "tool_call_update",
      toolCallId: "search-refresh",
      title: "Search workspace",
      kind: "search",
      status: "completed",
      locations: [{ path: "/workspace/acp-mobile/src/lib/auth.ts", line: 18 }],
      content: [{ type: "content", content: { type: "text", text: "refreshSession · 6 matches" } }],
    });
    this.#update(sessionId, {
      sessionUpdate: "tool_call_update",
      toolCallId: "read-auth",
      title: "Read auth.ts",
      kind: "read",
      status: "completed",
      locations: [{ path: "/workspace/acp-mobile/src/lib/auth.ts" }],
      content: [{
        type: "content",
        content: { type: "text", text: "export async function refreshSession() {\n  const next = await api.post(\"/auth/refresh\")\n  tokenStore.set(next.accessToken)\n  return next.accessToken\n}" },
      }],
    });
    this.#update(sessionId, {
      sessionUpdate: "tool_call_update",
      toolCallId: "edit-auth",
      title: "Edit auth.ts",
      kind: "edit",
      status: "pending",
      locations: [{ path: "/workspace/acp-mobile/src/lib/auth.ts" }],
    });
    this.#pendingPermissionId = "permission-edit-auth";
    this.#permissionSessions.set(this.#pendingPermissionId, sessionId);
    this.#emit({ type: "permission.requested", requestId: this.#pendingPermissionId, request: structuredClone(demoPermissionRequest) });
    this.#update(sessionId, { sessionUpdate: "state_update", state: "requires_action" });
  }
}

export const acpClient: AcpClient = new MockAcpClient();
