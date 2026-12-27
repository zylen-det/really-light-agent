export type RequestId = string | number | null;
export type AgentId = "rla";

export type ContentBlock =
  | { type: "text"; text: string }
  | { type: "image"; data: string; mimeType: string; name?: string }
  | { type: "resource_link"; uri: string; name: string; mimeType?: string; title?: string; description?: string; size?: number };

export type ToolCallContent =
  | { type: "content"; content: ContentBlock }
  | { type: "diff"; path: string; oldText?: string | null; newText: string }
  | { type: "terminal"; terminalId: string };

export interface ToolCallLocation {
  path: string;
  line?: number;
}

export interface ToolCallUpdate {
  toolCallId: string;
  title?: string;
  kind?: string;
  status?: string;
  content?: ToolCallContent[];
  locations?: ToolCallLocation[];
  rawInput?: unknown;
  rawOutput?: unknown;
}

export interface PlanEntry {
  content: string;
  priority: "high" | "medium" | "low";
  status: "pending" | "in_progress" | "completed";
}

export interface SessionConfigOptionValue {
  value: string;
  name: string;
  description?: string;
  group?: string;
}

export type SessionConfigOption =
  | {
      id?: string;
      configId: string;
      name: string;
      description?: string;
      category?: string;
      disabled?: boolean;
      type: "select";
      currentValue: string;
      options: Array<SessionConfigOptionValue | { group: string; options: SessionConfigOptionValue[] }>;
    }
  | {
      id?: string;
      configId: string;
      name: string;
      description?: string;
      category?: string;
      disabled?: boolean;
      type: "boolean";
      currentValue: boolean;
    }
  | {
      id?: string;
      configId: string;
      name: string;
      description?: string;
      category?: string;
      disabled?: boolean;
      type: "id";
      currentValue: string;
      options?: Array<SessionConfigOptionValue | { group: string; options: SessionConfigOptionValue[] }>;
    };

export interface InitializeRequest {
  protocolVersion: number;
  clientInfo?: { name: string; version?: string };
}

export interface InitializeResponse {
  protocolVersion: number;
  info: { name: string; version?: string };
  defaultCwd?: string;
  capabilities?: Record<string, unknown>;
}

export interface ListSessionsRequest {
  cursor?: string;
  limit?: number;
  cwd?: string;
}

export interface SessionInfo {
  sessionId: string;
  cwd: string;
  model?: string;
  reasoningEffort?: string;
  title?: string;
  updatedAt?: string;
  agentId: AgentId;
  agentName: string;
}

export interface ListSessionsResponse {
  sessions: SessionInfo[];
  nextCursor?: string;
}

export interface NewSessionRequest {
  agentId: AgentId;
  cwd: string;
  model?: string;
  reasoning?: string;
  additionalDirectories?: string[];
}

export interface NewSessionResponse {
  sessionId: string;
  configOptions?: SessionConfigOption[];
}

export interface ResumeSessionRequest {
  agentId: AgentId;
  sessionId: string;
  cwd?: string;
  replayFrom?: { type: "start" } | { type: "recent"; limit?: number };
  additionalDirectories?: string[];
}

export interface ResumeSessionResponse {
  sessionId: string;
  cwd?: string;
  model?: string;
  reasoningEffort?: string;
  configOptions?: SessionConfigOption[];
}

export interface CloseSessionRequest {
  sessionId: string;
  agentId?: AgentId;
}

export interface DeleteSessionRequest {
  sessionId: string;
  agentId: AgentId;
}

export interface PromptRequest {
  sessionId: string;
  prompt: ContentBlock[];
  mode?: string;
}

export interface PermissionOption {
  optionId: string;
  name: string;
  kind: "allow_once" | "allow_always" | "reject_once" | "reject_always";
}

export interface RequestPermissionRequest {
  sessionId: string;
  title?: string;
  description?: string;
  subject:
    | { type: "tool_call"; toolCall: ToolCallUpdate }
    | { type: "command"; command: string; cwd?: string };
  options: PermissionOption[];
}

export interface RequestPermissionResponse {
  outcome: { outcome: "selected"; optionId: string } | { outcome: "cancelled" };
}

export interface CreateElicitationRequest {
  sessionId: string;
  mode?: "form" | "url";
  message: string;
  requestedSchema?: unknown;
}

export interface CreateElicitationResponse {
  action: "accept" | "decline" | "cancel";
  content?: Record<string, unknown>;
}

export interface SetSessionConfigOptionRequest {
  sessionId: string;
  configId: string;
  type: "id" | "select" | "boolean";
  value: string | boolean;
}

export interface SetSessionConfigOptionResponse {
  configOptions?: SessionConfigOption[];
}

export interface AgentInfo {
  id: AgentId;
  name: string;
  description: string;
}

export type ConnectionState = "connecting" | "ready" | "disconnected";
export type AgentState = "idle" | "running" | "requires_action";

export interface SessionEvent {
  seq: number;
  type: string;
  sessionId?: string;
  turnId?: string;
  messageId?: string;
  attempt?: number;
  status?: string;
  text?: string;
  data?: unknown;
  role?: string;
  timestamp?: string;
}

export interface SessionSnapshot {
  id: string;
  cwd: string;
  model: string;
  reasoning: string;
  permissionMode: string;
  leaf: string;
  turnId?: string;
  text?: string;
  seq: number;
  active: boolean;
  queued: number;
  queuedMessages?: string[];
  pending?: Array<{ id: string; tool?: string; description?: string }>;
  title?: string;
  updatedAt?: string;
  compactCount: number;
  contextUsage?: {
    context_used?: number;
    context_max?: number;
    input?: number;
    input_total?: number;
    cache_read?: number;
    cache_write?: number;
    output?: number;
    reasoning?: number;
    total?: number;
    input_known?: boolean;
    cache_known?: boolean;
    output_known?: boolean;
    reasoning_known?: boolean;
    total_known?: boolean;
  };
  contextUsageKnown: boolean;
}

export interface SessionEntry {
  id: string;
  parentId?: string;
  seq?: number;
  type?: string;
  turnId?: string;
  messageId?: string;
  attempt?: number;
  status?: string;
  role?: string;
  text?: string;
  data?: unknown;
  event?: SessionEvent;
  timestamp?: string;
}

export interface AgentError {
  errorId: string;
  sessionId?: string;
  source: "rla";
  phase: "initialize" | "session" | "prompt" | "config" | "extension" | "process";
  kind: "authentication" | "connection" | "rate_limit" | "context_limit" | "cancelled" | "invalid_request" | "provider" | "internal" | "unknown";
  message: string;
  code?: string | number;
  statusCode?: number;
  retryable?: boolean;
  details?: unknown;
  timestamp: string;
}

export interface ChatMessage {
  id: string;
  messageId?: string;
  role: "user" | "assistant" | "thought";
  content: ContentBlock[];
  streaming?: boolean;
}

export type TrackedToolCall = ToolCallUpdate & {
  messageId?: string;
};

export interface PlanView {
  planId: string;
  entries: PlanEntry[];
}

export type ConversationItem =
  | { kind: "message"; id: string }
  | { kind: "plan"; id: string }
  | { kind: "tool"; id: string }
  | { kind: "permission"; id: string }
  | { kind: "elicitation"; id: string }
  | { kind: "error"; id: string };

export interface TerminalView {
  terminalId: string;
  command?: string;
  cwd?: string;
  output: string;
  exitCode?: number;
  signal?: string;
}

export interface PendingPermission {
  requestId: RequestId;
  request: RequestPermissionRequest;
  response?: RequestPermissionResponse;
}

export interface PendingElicitation {
  requestId: RequestId;
  request: CreateElicitationRequest;
  response?: CreateElicitationResponse;
}

export interface UsageUpdate {
  used: number;
  size: number;
  input?: number;
  inputTotal?: number;
  cacheRead?: number;
  cacheWrite?: number;
  output?: number;
  reasoning?: number;
  total?: number;
  inputKnown?: boolean;
  cacheKnown?: boolean;
  outputKnown?: boolean;
  reasoningKnown?: boolean;
  totalKnown?: boolean;
  cost?: { amount: number; currency: string };
}

export type AcpEvent =
  | { type: "connection.changed"; state: ConnectionState }
  | { type: "session.event"; event: SessionEvent }
  | { type: "session.snapshot"; snapshot: SessionSnapshot }
  | { type: "permission.requested"; requestId: RequestId; request: RequestPermissionRequest }
  | { type: "permission.resolved"; requestId: RequestId; response: RequestPermissionResponse }
  | { type: "elicitation.requested"; requestId: RequestId; request: CreateElicitationRequest }
  | { type: "elicitation.resolved"; requestId: RequestId; response: CreateElicitationResponse }
  | { type: "sessions.changed"; response: ListSessionsResponse }
  | { type: "agent.error"; error: AgentError }
  | { type: "toast"; message: string };

export type AcpEventListener = (event: AcpEvent) => void;
export const requestIdKey = (requestId: RequestId) => `${typeof requestId}:${String(requestId)}`;

export interface HistoryPage {
  events: SessionEvent[];
  oldest: number;
  newest: number;
  count: number;
}

export interface ProviderSummary {
  id: string;
  name?: string;
  protocol: string;
  base_url?: string;
  connected?: boolean;
}

export interface EcosystemManagedItem {
  kind: "mcp" | "skill";
  name: string;
  description?: string;
  enabled: boolean;
  health?: string;
  error?: string;
  toolCount?: number;
  removable?: boolean;
}

export interface AcpClient {
  subscribe(listener: AcpEventListener): () => void;
  endpoint?(): Promise<string> | string;
  setEndpoint?(url: string): Promise<void> | void;
  historyBefore?(sessionId: string, before: number, limit?: number): Promise<HistoryPage>;
  initialize(request: InitializeRequest): Promise<InitializeResponse>;
  listAgents(): Promise<{ agents: AgentInfo[] }>;
  listSessions(request?: ListSessionsRequest): Promise<ListSessionsResponse>;
  createSession(request: NewSessionRequest): Promise<NewSessionResponse>;
  resumeSession(request: ResumeSessionRequest): Promise<ResumeSessionResponse>;
  closeSession(request: CloseSessionRequest): Promise<void>;
  deleteSession(request: DeleteSessionRequest): Promise<ListSessionsResponse>;
  forkSession?(sessionId: string, cwd: string): Promise<{ sessionId: string; title?: string; cwd?: string }>;
  compactSession?(sessionId: string): Promise<{ queued: boolean; message: string }>;
  listProviders?(): Promise<ProviderSummary[]>;
  connectProvider?(params: {
    id: string;
    name?: string;
    protocol?: string;
    baseUrl?: string;
    apiKey?: string;
  }): Promise<{ id: string; models: string[] }>;
  removeProvider?(id: string): Promise<void>;
  listEcosystem?(sessionId: string, kind: "mcp" | "skill" | "extension"): Promise<EcosystemManagedItem[]>;
  manageEcosystem?(params: {
    sessionId: string;
    kind: "mcp" | "skill" | "extension";
    action: "toggle" | "install" | "connect" | "remove";
    name?: string;
    source?: string;
    transport?: string;
    enabled?: boolean;
    confirmed: boolean;
  }): Promise<{ ok: boolean; warning?: string }>;
  sendPrompt(request: PromptRequest): Promise<void>;
  cancel(sessionId: string): Promise<void>;
  resolvePermission(requestId: RequestId, response: RequestPermissionResponse): Promise<void>;
  submitElicitation(requestId: RequestId, response: CreateElicitationResponse): Promise<void>;
  setConfigOption(request: SetSessionConfigOptionRequest): Promise<SetSessionConfigOptionResponse>;
}
