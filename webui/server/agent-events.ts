import type { SessionNotification, SessionUpdate } from "@agentclientprotocol/sdk";
import { toV2SessionNotification } from "./acp-compat";

export type NormalizedSessionUpdate = {
  type: "session.update";
  notification: {
    sessionId: string;
    update: Record<string, unknown> & { sessionUpdate: string };
  };
};

export type AgentErrorSource = "rla-acp" | "opencode-acp" | "pi-rpc" | "agent-bridge";
export type AgentErrorPhase = "initialize" | "session" | "prompt" | "config" | "extension" | "process";
export type AgentErrorKind = "authentication" | "connection" | "rate_limit" | "context_limit" | "cancelled" | "invalid_request" | "provider" | "internal" | "unknown";

export type NormalizedAgentError = {
  errorId: string;
  sessionId?: string;
  source: AgentErrorSource;
  phase: AgentErrorPhase;
  kind: AgentErrorKind;
  message: string;
  code?: string | number;
  statusCode?: number;
  retryable?: boolean;
  details?: unknown;
  timestamp: string;
};

export type NormalizedAgentErrorEvent = {
  type: "agent.error";
  error: NormalizedAgentError;
};

export type AgentErrorContext = {
  sessionId?: string;
  source: AgentErrorSource;
  phase: AgentErrorPhase;
  kind?: AgentErrorKind;
  code?: string | number;
  statusCode?: number;
  retryable?: boolean;
  details?: unknown;
};

const recordOf = (value: unknown): Record<string, unknown> => value !== null && typeof value === "object"
  ? value as Record<string, unknown>
  : {};

const classifyError = (message: string, code?: string | number): AgentErrorKind => {
  const normalized = message.toLowerCase();
  if (code === -32000 || /auth|api key|credential|unauthorized|forbidden/.test(normalized)) return "authentication";
  if (code === -32800 || /abort|cancel/.test(normalized)) return "cancelled";
  if (code === -32602) return "invalid_request";
  if (/rate.?limit|too many requests|\b429\b|quota/.test(normalized)) return "rate_limit";
  if (/context|token limit|max.?token|too long/.test(normalized)) return "context_limit";
  if (/connect|network|socket|dns|timeout|timed out|econn/.test(normalized)) return "connection";
  if (/provider|model|overload|\b5\d\d\b/.test(normalized)) return "provider";
  if (code === -32603) return "internal";
  return "unknown";
};

/**
 * Normalizes provider-specific event shapes before AgentBridge emits them to
 * the browser. It also owns generated OpenCode message IDs so adapters remain
 * independent from the WebSocket/UI protocol.
 */
export class AgentEventNormalizer {
  readonly #messageIds = new Map<string, string>();

  openCodeSessionUpdate(notification: SessionNotification): NormalizedSessionUpdate | undefined {
    const translated = toV2SessionNotification(notification, (sessionId, update) => this.#messageId(sessionId, update));
    return translated ? { type: "session.update", notification: translated } : undefined;
  }

  sessionUpdate(sessionId: string, update: Record<string, unknown>): NormalizedSessionUpdate {
    return {
      type: "session.update",
      notification: {
        sessionId,
        update: update as Record<string, unknown> & { sessionUpdate: string },
      },
    };
  }

  state(sessionId: string, state: "idle" | "running" | "requires_action", stopReason?: string): NormalizedSessionUpdate {
    return this.sessionUpdate(sessionId, { sessionUpdate: "state_update", state, stopReason });
  }

  error(error: unknown, context: AgentErrorContext): NormalizedAgentErrorEvent {
    const value = recordOf(error);
    const nestedData = recordOf(value.data);
    const message = error instanceof Error
      ? error.message
      : typeof value.message === "string"
        ? value.message
        : String(error);
    const code = context.code ?? (typeof value.code === "number" || typeof value.code === "string" ? value.code : undefined);
    const statusCode = context.statusCode ?? (typeof nestedData.statusCode === "number" ? nestedData.statusCode : undefined);
    const retryable = context.retryable ?? (typeof nestedData.isRetryable === "boolean" ? nestedData.isRetryable : undefined);
    return {
      type: "agent.error",
      error: {
        errorId: crypto.randomUUID(),
        sessionId: context.sessionId,
        source: context.source,
        phase: context.phase,
        kind: context.kind ?? classifyError(message, code),
        message,
        code,
        statusCode,
        retryable,
        details: context.details ?? value.data,
        timestamp: new Date().toISOString(),
      },
    };
  }

  resetSession(sessionId: string) {
    for (const key of this.#messageIds.keys()) {
      if (key.startsWith(`${sessionId}:`)) this.#messageIds.delete(key);
    }
  }

  #messageId(sessionId: string, update: SessionUpdate) {
    const key = `${sessionId}:${update.sessionUpdate}`;
    let id = this.#messageIds.get(key);
    if (!id) {
      id = crypto.randomUUID();
      this.#messageIds.set(key, id);
    }
    return id;
  }
}
