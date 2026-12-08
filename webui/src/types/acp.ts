import type {
  CloseSessionRequest as AcpCloseSessionRequest,
  ContentBlock,
  CreateElicitationRequest,
  CreateElicitationResponse,
  InitializeRequest,
  InitializeResponse,
  ListSessionsRequest,
  ListSessionsResponse as AcpListSessionsResponse,
  NewSessionRequest as AcpNewSessionRequest,
  NewSessionResponse,
  PromptRequest,
  RequestId,
  RequestPermissionRequest,
  RequestPermissionResponse,
  ResumeSessionRequest as AcpResumeSessionRequest,
  ResumeSessionResponse,
  SetSessionConfigOptionRequest,
  SetSessionConfigOptionResponse,
  SessionInfo as AcpSessionInfo,
  UpdateSessionNotification,
} from "@agentclientprotocol/sdk/experimental/v2";

export type {
  ContentBlock,
  CreateElicitationRequest,
  CreateElicitationResponse,
  InitializeRequest,
  InitializeResponse,
  ListSessionsRequest,
  NewSessionResponse,
  PermissionOption,
  PlanEntry,
  PromptRequest,
  RequestId,
  RequestPermissionRequest,
  RequestPermissionResponse,
  ResumeSessionResponse,
  SetSessionConfigOptionRequest,
  SetSessionConfigOptionResponse,
  SessionConfigOption,
  SessionUpdate,
  ToolCallContent,
  ToolCallUpdate,
  UsageUpdate,
} from "@agentclientprotocol/sdk/experimental/v2";

export type AgentId = "rla" | "opencode" | "pi";

export interface AgentInfo {
  id: AgentId;
  name: string;
  description: string;
}

export interface SessionInfo extends AcpSessionInfo {
  agentId: AgentId;
  agentName: string;
}

export interface ListSessionsResponse extends Omit<AcpListSessionsResponse, "sessions"> {
  sessions: SessionInfo[];
}

export interface NewSessionRequest extends AcpNewSessionRequest {
  agentId: AgentId;
}

export interface ResumeSessionRequest extends AcpResumeSessionRequest {
  agentId: AgentId;
}

export interface CloseSessionRequest extends AcpCloseSessionRequest {
  agentId?: AgentId;
}

export interface DeleteSessionRequest {
  sessionId: string;
  agentId: AgentId;
}

export type ConnectionState = "connecting" | "ready" | "disconnected";
export type AgentState = "idle" | "running" | "requires_action";

export interface AgentError {
  errorId: string;
  sessionId?: string;
  source: "rla-acp" | "opencode-acp" | "pi-rpc";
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
  role: "user" | "assistant" | "thought";
  content: ContentBlock[];
  streaming?: boolean;
}

export interface PlanView {
  planId: string;
  entries: import("@agentclientprotocol/sdk/experimental/v2").PlanEntry[];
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

export type AcpEvent =
  | { type: "connection.changed"; state: ConnectionState }
  | { type: "session.update"; notification: UpdateSessionNotification }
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
  updates: UpdateSessionNotification["update"][];
  oldest: number;
  newest: number;
  count: number;
}

/**
 * Transport-independent client boundary using ACP v2 request, response, and
 * notification payloads. Connection framing remains the adapter's concern.
 */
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
  sendPrompt(request: PromptRequest): Promise<void>;
  cancel(sessionId: string): Promise<void>;
  resolvePermission(requestId: RequestId, response: RequestPermissionResponse): Promise<void>;
  submitElicitation(requestId: RequestId, response: CreateElicitationResponse): Promise<void>;
  setConfigOption(request: SetSessionConfigOptionRequest): Promise<SetSessionConfigOptionResponse>;
}
