import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import type { FC } from "react";
import {
  AssistantRuntimeProvider,
  useExternalStoreRuntime,
} from "@assistant-ui/react";
import type { AppendMessage, ThreadMessageLike } from "@assistant-ui/react";
import { createClientId } from "./lib/client-id";
import {
  clearTimelineKeysForMessage,
  finishMessagesById,
  isUiMessageForDaemonId,
  uiMessageKey,
  upsertChatMessage,
  upsertTrackedToolCall,
} from "./lib/message-state";
import { UserEchoes } from "./lib/user-echo";
import { configSummary } from "./lib/config-label";
import { requestIdKey } from "./types/acp";
import type {
  AcpClient,
  AcpEvent,
  AgentError,
  AgentId,
  AgentInfo,
  AgentState,
  ChatMessage,
  ConnectionState,
  ContentBlock,
  ConversationItem,
  CreateElicitationResponse,
  EcosystemManagedItem,
  InitializeResponse,
  PendingElicitation,
  PendingPermission,
  PlanView,
  ProviderSummary,
  SessionConfigOption,
  SessionEvent,
  SessionInfo,
  SessionSnapshot,
  TerminalView,
  TrackedToolCall,
  UsageUpdate,
} from "./types/acp";
import { Conversation } from "./components/chat/Conversation";
import type { ConversationScroller } from "./components/chat/Conversation";
import { AppSheet } from "./components/layout/AppSheet";
import type { SheetKind } from "./components/layout/AppSheet";
import { Composer } from "./components/layout/Composer";
import { Sidebar } from "./components/layout/Sidebar";
import { Topbar } from "./components/layout/Topbar";

interface AppProps {
  client: AcpClient;
}

type MessageUpdate = { messageId: string; partId?: string; content?: ContentBlock[] | null };
type MessageChunk = { messageId: string; partId?: string; content: ContentBlock };

const toolKindOf = (name: string): string => {
  switch (name.trim().toLowerCase()) {
    case "read":
      return "read";
    case "edit":
    case "write":
    case "patch":
      return "edit";
    case "grep":
    case "glob":
    case "find":
    case "search":
    case "web_search":
    case "web_search_exa":
      return "search";
    case "command":
    case "bash":
    case "shell":
    case "execute":
    case "run":
      return "execute";
    default:
      return "other";
  }
};

const recentReplayLimit = 40;
const historyPageLimit = 40;
const initialVisibleItems = 12;
const visiblePageStep = 15;

const workspaceName = (cwd?: string) => cwd?.split("/").filter(Boolean).at(-1) ?? "workspace";

const textOfContent = (content: ContentBlock[] | undefined) =>
  (content ?? [])
    .filter((block) => block.type === "text" && typeof (block as { text?: unknown }).text === "string")
    .map((block) => String((block as { text: string }).text))
    .join("");

type ThreadMessageLikePart = Exclude<ThreadMessageLike["content"], string>[number];

const chatMessageToParts = (message: ChatMessage): ThreadMessageLikePart[] => {
  const parts: ThreadMessageLikePart[] = [];
  for (const block of message.content) {
    if (block.type === "text" && "text" in block) {
      const text = String(block.text);
      const prev = parts.at(-1);
      if (message.role === "thought") {
        if (prev?.type === "reasoning") {
          parts[parts.length - 1] = { type: "reasoning", text: prev.text + text };
        } else {
          parts.push({ type: "reasoning", text });
        }
      } else {
        if (prev?.type === "text") {
          parts[parts.length - 1] = { type: "text", text: prev.text + text };
        } else {
          parts.push({ type: "text", text });
        }
      }
    } else if (
      block.type === "image" &&
      "data" in block &&
      typeof block.data === "string" &&
      "mimeType" in block &&
      typeof block.mimeType === "string" &&
      ["image/png", "image/jpeg", "image/gif", "image/webp"].includes(block.mimeType)
    ) {
      parts.push({ type: "image", image: `data:${block.mimeType};base64,${block.data}` });
    } else if (block.type === "resource_link" && "uri" in block && "name" in block) {
      parts.push({
        type: "data",
        name: "acp-resource",
        data: { role: message.role, resource: block },
      });
    }
  }
  if (parts.length === 0) {
    parts.push(
      message.role === "thought" ? { type: "reasoning", text: "" } : { type: "text", text: "" },
    );
  }
  return parts;
};

export const App: FC<AppProps> = ({ client }) => {
  const [connection, setConnection] = useState<ConnectionState>("connecting");
  const [endpoint, setEndpoint] = useState(() =>
    typeof client.endpoint === "function" ? String(client.endpoint()) : "ws://127.0.0.1:8788",
  );
  const [initialization, setInitialization] = useState<InitializeResponse>();
  const [agentState, setAgentState] = useState<AgentState>("idle");
  const [sessionReady, setSessionReady] = useState(false);
  const [agents, setAgents] = useState<AgentInfo[]>([]);
  const [sessions, setSessions] = useState<SessionInfo[]>([]);
  const [activeSessionId, setActiveSessionId] = useState("");
  const [sessionSearch, setSessionSearch] = useState("");
  const [sidebarOpen, setSidebarOpen] = useState(false);
  const [sheet, setSheet] = useState<SheetKind>(null);
  const [sheetToolId, setSheetToolId] = useState<string | null>(null);
  const [createError, setCreateError] = useState("");
  const [creatingSession, setCreatingSession] = useState(false);
  const [providers, setProviders] = useState<ProviderSummary[]>([]);
  const [ecosystemTab, setEcosystemTab] = useState<"mcp" | "skill" | "extension">("mcp");
  const [ecosystemItems, setEcosystemItems] = useState<EcosystemManagedItem[]>([]);
  const [attachments, setAttachments] = useState<File[]>([]);
  const [timeline, setTimeline] = useState<ConversationItem[]>([]);
  const [messages, setMessages] = useState<ChatMessage[]>([]);
  const [errors, setErrors] = useState<AgentError[]>([]);
  const [plans, setPlans] = useState<PlanView[]>([]);
  const [toolCalls, setToolCalls] = useState<TrackedToolCall[]>([]);
  const [terminals, setTerminals] = useState<TerminalView[]>([]);
  const [permissions, setPermissions] = useState<PendingPermission[]>([]);
  const [elicitations, setElicitations] = useState<PendingElicitation[]>([]);
  const [configOptions, setConfigOptions] = useState<SessionConfigOption[]>([]);
  const [usage, setUsage] = useState<UsageUpdate>();
  const [toast, setToast] = useState("");
  const [toastVisible, setToastVisible] = useState(false);
  const [visibleTailCount, setVisibleTailCount] = useState(initialVisibleItems);
  const [snapToken, setSnapToken] = useState(0);

  const terminalDecodersRef = useRef(new Map<string, TextDecoder>());
  const timelineKeysRef = useRef(new Set<string>());
  const toolMessageIdsRef = useRef(new Map<string, string>());
  const userEchoesRef = useRef(new UserEchoes());
  const currentSessionIdRef = useRef("");
  const sessionOperationGenerationRef = useRef(0);
  const oldestLoadedSeqRef = useRef(0);
  const historyReadyRef = useRef(false);
  const historyLoadingRef = useRef(false);
  const historyExhaustedRef = useRef(false);
  const replayingRef = useRef(false);
  const replayQueueRef = useRef<SessionEvent[]>([]);
  const prependTimelineRef = useRef<ConversationItem[] | null>(null);
  const prependTimelineKeysRef = useRef<Set<string> | null>(null);
  const conversationScrollerRef = useRef<ConversationScroller | undefined>(undefined);
  const composerElementRef = useRef<HTMLDivElement | null>(null);
  const composerResizeFrameRef = useRef<number | undefined>(undefined);
  const toastTimerRef = useRef<number | undefined>(undefined);
  const activeSessionIdRef = useRef(activeSessionId);
  const sessionReadyRef = useRef(sessionReady);
  const attachmentsRef = useRef(attachments);
  const agentsRef = useRef(agents);
  activeSessionIdRef.current = activeSessionId;
  sessionReadyRef.current = sessionReady;
  attachmentsRef.current = attachments;
  agentsRef.current = agents;

  const showToast = useCallback((message: string) => {
    window.clearTimeout(toastTimerRef.current);
    setToast(message);
    setToastVisible(true);
    toastTimerRef.current = window.setTimeout(() => setToastVisible(false), 1450);
  }, []);

  const finishMessageStreaming = useCallback(() => {
    setMessages((current) =>
      current.some((message) => message.streaming)
        ? current.map((message) => ({ ...message, streaming: false }))
        : current,
    );
  }, []);

  const resetSessionView = useCallback(() => {
    conversationScrollerRef.current?.reset();
    setAgentState("idle");
    setTimeline([]);
    setMessages([]);
    setErrors([]);
    setPlans([]);
    setToolCalls([]);
    setTerminals([]);
    setUsage(undefined);
    setConfigOptions([]);
    setVisibleTailCount(initialVisibleItems);
    terminalDecodersRef.current.clear();
    timelineKeysRef.current.clear();
    toolMessageIdsRef.current.clear();
    oldestLoadedSeqRef.current = 0;
    historyReadyRef.current = false;
    historyLoadingRef.current = false;
    historyExhaustedRef.current = false;
    replayingRef.current = false;
    replayQueueRef.current = [];
    prependTimelineRef.current = null;
    prependTimelineKeysRef.current = null;
    userEchoesRef.current.reset();
  }, []);

  const addTimelineItem = useCallback((kind: ConversationItem["kind"], id: string) => {
    const key = `${kind}:${id}`;
    if (timelineKeysRef.current.has(key)) return;
    if (prependTimelineRef.current) {
      if (prependTimelineKeysRef.current?.has(key)) return;
      prependTimelineKeysRef.current?.add(key);
      prependTimelineRef.current.push({ kind, id } as ConversationItem);
      return;
    }
    timelineKeysRef.current.add(key);
    setTimeline((current) => [...current, { kind, id } as ConversationItem]);
    if (!replayingRef.current) {
      setVisibleTailCount((count) => count + 1);
    }
  }, []);

  const upsertMessage = useCallback(
    (role: ChatMessage["role"], update: MessageUpdate | MessageChunk, append: boolean) => {
      // React may run the updater after the history page has finished applying.
      const historical = prependTimelineRef.current !== null;
      const streaming = append && !historical && !replayingRef.current;
      const messageId = uiMessageKey(role, update.messageId, update.partId);
      addTimelineItem("message", messageId);
      setMessages((current) =>
        upsertChatMessage(current, role, update, append, streaming, !historical).messages,
      );
    },
    [addTimelineItem],
  );

  const upsertToolCall = useCallback(
    (patch: TrackedToolCall) => {
      if (patch.messageId) {
        toolMessageIdsRef.current.set(patch.toolCallId, patch.messageId);
      }
      addTimelineItem("tool", patch.toolCallId);
      if (!prependTimelineRef.current) finishMessageStreaming();
      setToolCalls((current) => upsertTrackedToolCall(current, patch));
    },
    [addTimelineItem, finishMessageStreaming],
  );

  const applySessionEvent = useCallback(
    (sessionId: string, ev: SessionEvent) => {
      if (prependTimelineRef.current) {
        if (ev.type === "status" || ev.type === "turn_end" || ev.type === "usage") {
          return;
        }
      }
      if (sessionId !== currentSessionIdRef.current) return;

      if (replayingRef.current) {
        replayQueueRef.current.push(ev);
        return;
      }

      if (
        typeof ev.seq === "number" &&
        ev.seq > 0 &&
        (oldestLoadedSeqRef.current === 0 || ev.seq < oldestLoadedSeqRef.current)
      ) {
        oldestLoadedSeqRef.current = ev.seq;
      }

      const messageId = ev.messageId || ev.turnId || `history-${ev.seq}`;
      switch (ev.type) {
        case "message": {
          if (ev.role === "user") {
            const userMsgId = ev.messageId || (ev.turnId ? `${ev.turnId}:user` : `history-${ev.seq}:user`);
            const text = ev.text ?? "";
            if (!userEchoesRef.current.suppress(userMsgId, text)) {
              upsertMessage("user", { messageId: userMsgId, content: [{ type: "text", text }] }, false);
            }
          } else {
            upsertMessage("assistant", { messageId, content: [{ type: "text", text: ev.text ?? "" }] }, true);
          }
          break;
        }
        case "delta":
        case "text":
          upsertMessage("assistant", { messageId, content: { type: "text", text: ev.text ?? "" } }, true);
          break;
        case "summary":
          setUsage(undefined);
          upsertMessage("assistant", { messageId, content: { type: "text", text: ev.text ?? "" } }, true);
          break;
        case "reasoning_delta": {
          const partId = typeof (ev.data as { id?: unknown } | undefined)?.id === "string"
            ? String((ev.data as { id: string }).id)
            : undefined;
          upsertMessage("thought", { messageId, partId, content: { type: "text", text: ev.text ?? "" } }, true);
          break;
        }
        case "reasoning_end": {
          const partId = typeof (ev.data as { id?: unknown } | undefined)?.id === "string"
            ? String((ev.data as { id: string }).id)
            : undefined;
          upsertMessage("thought", { messageId, partId, content: [{ type: "text", text: ev.text ?? "" }] }, false);
          break;
        }
        case "message_start":
          finishMessageStreaming();
          if (!prependTimelineRef.current) setAgentState("running");
          break;
        case "message_reset": {
          const resetId = ev.messageId ?? "";
          if (resetId !== "") {
            const removedTools = clearTimelineKeysForMessage(
              timelineKeysRef.current,
              toolMessageIdsRef.current,
              resetId,
            );
            setMessages((current) =>
              current.filter(
                (message) =>
                  message.messageId !== resetId && !isUiMessageForDaemonId(message.id, resetId),
              ),
            );
            setToolCalls((current) =>
              current.filter(
                (toolCall) => toolCall.messageId !== resetId && !removedTools.has(toolCall.toolCallId),
              ),
            );
            setTimeline((current) =>
              current.filter((item) => {
                if (item.kind === "message" && isUiMessageForDaemonId(item.id, resetId)) {
                  return false;
                }
                if (item.kind === "tool" && removedTools.has(item.id)) {
                  return false;
                }
                return true;
              }),
            );
          }
          break;
        }
        case "message_end":
          if (ev.messageId) {
            setMessages((current) => finishMessagesById(current, ev.messageId!));
          }
          break;
        case "status": {
          const text = (ev.text ?? "").trim();
          if (text !== "") showToast(text);
          break;
        }
        case "turn_end":
          setAgentState("idle");
          setMessages((current) => current.map((message) => ({ ...message, streaming: false })));
          break;
        case "error": {
          const info = (ev.data ?? {}) as {
            category?: string;
            message?: string;
            nextStep?: string;
            statusCode?: number;
            retryable?: boolean;
          };
          const rawMessage =
            typeof ev.text === "string" && ev.text.trim() !== ""
              ? ev.text
              : info.message
                ? info.nextStep
                  ? `${info.message} ${info.nextStep}`
                  : info.message
                : "Agent turn failed";
          const category = info.category ?? "";
          const kind: AgentError["kind"] =
            category === "auth"
              ? "authentication"
              : category === "network"
                ? "connection"
                : category === "rate_limit"
                  ? "rate_limit"
                  : category === "quota" || category === "model" || category === "provider"
                    ? "provider"
                    : category === "internal"
                      ? "internal"
                      : "unknown";
          const errorId =
            typeof ev.seq === "number" && ev.seq > 0
              ? `seq:${ev.seq}`
              : `err:${Date.now()}:${Math.random().toString(36).slice(2, 8)}`;
          const agentError: AgentError = {
            errorId,
            sessionId,
            source: "rla",
            phase: "prompt",
            kind,
            message: rawMessage,
            statusCode: info.statusCode,
            retryable: info.retryable,
            timestamp: new Date().toISOString(),
          };
          addTimelineItem("error", errorId);
          setErrors((current) =>
            current.some((candidate) => candidate.errorId === errorId)
              ? current
              : [...current, agentError],
          );
          break;
        }
        case "tool_start":
        case "tool_input": {
          const call = (ev.data ?? {}) as { id?: string; name?: string; input?: string };
          if (call.id) {
            let rawInput: unknown = call.input;
            if (typeof call.input === "string" && call.input !== "") {
              try {
                rawInput = JSON.parse(call.input);
              } catch {
                rawInput = call.input;
              }
            }
            upsertToolCall({
              toolCallId: call.id,
              messageId,
              title: call.name,
              kind: call.name ? toolKindOf(call.name) : undefined,
              status: "in_progress",
              rawInput,
            });
          }
          break;
        }
        case "tool_end": {
          const payload = (ev.data ?? {}) as {
            data?: {
              tool_call_id?: string;
              tool_name?: string;
              result?: { type?: string; data?: { text?: string; error?: string } };
            };
          };
          const d = payload.data;
          if (d?.tool_call_id) {
            const isErr = d.result?.type === "error";
            const text = isErr ? (d.result?.data?.error || d.result?.data?.text || "") : (d.result?.data?.text || "");
            upsertToolCall({
              toolCallId: d.tool_call_id,
              messageId,
              title: d.tool_name,
              kind: d.tool_name ? toolKindOf(d.tool_name) : undefined,
              status: isErr ? "failed" : "completed",
              content: text ? [{ type: "content", content: { type: "text", text } }] : undefined,
            });
          }
          break;
        }
        case "usage": {
          const u = (ev.data ?? {}) as NonNullable<SessionSnapshot["contextUsage"]>;
          setUsage((prev) => {
            const nextUsed = u.context_used ?? prev?.used ?? 0;
            const nextSize = u.context_max && u.context_max > 0 ? u.context_max : (prev?.size ?? 0);
            if (!prev) {
              return {
                used: nextUsed,
                size: nextSize,
                input: u.input ?? 0,
                inputTotal: u.input_total ?? 0,
                cacheRead: u.cache_read ?? 0,
                cacheWrite: u.cache_write ?? 0,
                output: u.output ?? 0,
                reasoning: u.reasoning ?? 0,
                total: u.total ?? 0,
                inputKnown: Boolean(u.input_known),
                cacheKnown: Boolean(u.cache_known),
                outputKnown: Boolean(u.output_known),
                reasoningKnown: Boolean(u.reasoning_known),
                totalKnown: Boolean(u.total_known),
              };
            }
            const inputKnown = Boolean(prev.inputKnown && u.input_known);
            const cacheKnown = Boolean(prev.cacheKnown && u.cache_known);
            const outputKnown = Boolean(prev.outputKnown && u.output_known);
            const reasoningKnown = Boolean(prev.reasoningKnown && u.reasoning_known);
            const totalKnown = Boolean(prev.totalKnown && u.total_known);
            return {
              used: nextUsed,
              size: nextSize,
              input: (prev.input ?? 0) + (u.input ?? 0),
              inputTotal: (prev.inputTotal ?? 0) + (u.input_total ?? 0),
              cacheRead: (prev.cacheRead ?? 0) + (u.cache_read ?? 0),
              cacheWrite: (prev.cacheWrite ?? 0) + (u.cache_write ?? 0),
              output: (prev.output ?? 0) + (u.output ?? 0),
              reasoning: (prev.reasoning ?? 0) + (u.reasoning ?? 0),
              total: (prev.total ?? 0) + (u.total ?? 0),
              inputKnown,
              cacheKnown,
              outputKnown,
              reasoningKnown,
              totalKnown,
            };
          });
          break;
        }
      }
    },
    [
      addTimelineItem,
      finishMessageStreaming,
      showToast,
      upsertMessage,
      upsertToolCall,
    ],
  );

  const handleEvent = useCallback(
    (event: AcpEvent) => {
      switch (event.type) {
        case "connection.changed":
          setConnection(event.state);
          break;
        case "sessions.changed":
          setSessions(event.response.sessions);
          break;
        case "session.snapshot": {
          const snap = event.snapshot;
          if (snap.id === currentSessionIdRef.current) {
            setAgentState(snap.active ? "running" : "idle");
            if (snap.contextUsageKnown && snap.contextUsage) {
              const cu = snap.contextUsage;
              setUsage({
                used: cu.context_used ?? 0,
                size: cu.context_max ?? 0,
                input: cu.input,
                inputTotal: cu.input_total,
                cacheRead: cu.cache_read,
                cacheWrite: cu.cache_write,
                output: cu.output,
                reasoning: cu.reasoning,
                total: cu.total,
                inputKnown: Boolean(cu.input_known),
                cacheKnown: Boolean(cu.cache_known),
                outputKnown: Boolean(cu.output_known),
                reasoningKnown: Boolean(cu.reasoning_known),
                totalKnown: Boolean(cu.total_known),
              });
            }
          }
          setSessions((current) =>
            current.map((s) =>
              s.sessionId === snap.id
                ? { ...s, title: snap.title || s.title, updatedAt: snap.updatedAt || s.updatedAt }
                : s,
            ),
          );
          break;
        }
        case "session.event":
          if (event.event.sessionId) {
            applySessionEvent(event.event.sessionId, event.event);
          }
          break;
        case "agent.error":
          if (event.error.sessionId === currentSessionIdRef.current) {
            addTimelineItem("error", event.error.errorId);
            setErrors((current) =>
              current.some((error) => error.errorId === event.error.errorId)
                ? current
                : [...current, event.error],
            );
          } else {
            showToast(event.error.message);
          }
          break;
        case "permission.requested":
          if (event.request.sessionId === currentSessionIdRef.current) {
            addTimelineItem("permission", requestIdKey(event.requestId));
          }
          setPermissions((current) =>
            current.some((permission) => permission.requestId === event.requestId)
              ? current.map((permission) =>
                  permission.requestId === event.requestId
                    ? { requestId: event.requestId, request: event.request }
                    : permission,
                )
              : [...current, { requestId: event.requestId, request: event.request }],
          );
          break;
        case "permission.resolved":
          setPermissions((current) =>
            current.map((permission) =>
              permission.requestId === event.requestId
                ? { ...permission, response: event.response }
                : permission,
            ),
          );
          break;
        case "elicitation.requested": {
          const requestSessionId =
            "sessionId" in event.request ? String(event.request.sessionId) : undefined;
          if (requestSessionId === currentSessionIdRef.current) {
            addTimelineItem("elicitation", requestIdKey(event.requestId));
          }
          setElicitations((current) =>
            current.some((elicitation) => elicitation.requestId === event.requestId)
              ? current.map((elicitation) =>
                  elicitation.requestId === event.requestId
                    ? { requestId: event.requestId, request: event.request }
                    : elicitation,
                )
              : [...current, { requestId: event.requestId, request: event.request }],
          );
          break;
        }
        case "elicitation.resolved":
          setElicitations((current) =>
            current.map((elicitation) =>
              elicitation.requestId === event.requestId
                ? { ...elicitation, response: event.response }
                : elicitation,
            ),
          );
          break;
        case "toast":
          showToast(event.message);
          break;
      }
    },
    [addTimelineItem, applySessionEvent, showToast],
  );

  const initializeBackend = useCallback(
    async (operationGeneration: number) => {
      const initialized = await client.initialize({
        protocolVersion: 1,
        clientInfo: { name: "rla-webui", version: "0.1.0" },
      });
      if (operationGeneration !== sessionOperationGenerationRef.current) return;
      setInitialization(initialized);
      const [availableAgents, listed] = await Promise.all([
        client.listAgents(),
        client.listSessions(),
      ]);
      if (operationGeneration !== sessionOperationGenerationRef.current) return;
      setAgents(availableAgents.agents);
      setSessions(listed.sessions);
      const first = listed.sessions[0];
      if (!first) {
        setSessionReady(false);
        return;
      }
      currentSessionIdRef.current = first.sessionId;
      setActiveSessionId(first.sessionId);
      replayingRef.current = true;
      replayQueueRef.current = [];
      const resumed = await client.resumeSession({
        sessionId: first.sessionId,
        agentId: first.agentId,
        cwd: first.cwd,
        replayFrom: { type: "recent", limit: recentReplayLimit },
      });
      if (
        operationGeneration !== sessionOperationGenerationRef.current ||
        currentSessionIdRef.current !== first.sessionId
      ) {
        return;
      }
      if (replayingRef.current) {
        replayingRef.current = false;
        const queued = replayQueueRef.current;
        replayQueueRef.current = [];
        for (const item of queued) applySessionEvent(first.sessionId, item);
        historyReadyRef.current = true;
        finishMessageStreaming();
        if (queued.length > 0) {
          setVisibleTailCount(initialVisibleItems);
          setSnapToken((token) => token + 1);
        }
      }
      setConfigOptions(resumed.configOptions ?? []);
      setSessionReady(true);
    },
    [applySessionEvent, client, finishMessageStreaming],
  );

  useEffect(() => {
    const unsubscribe = client.subscribe(handleEvent);
    const generation = ++sessionOperationGenerationRef.current;
    void initializeBackend(generation).catch((error: unknown) => {
      setConnection("disconnected");
      showToast(error instanceof Error ? error.message : "Unable to initialize ACP backend");
    });
    return () => {
      unsubscribe();
      window.cancelAnimationFrame(composerResizeFrameRef.current ?? 0);
      window.clearTimeout(toastTimerRef.current);
    };
  }, [client, handleEvent, initializeBackend, showToast]);

  const setComposerRef = useCallback((element: HTMLDivElement | null) => {
    composerElementRef.current = element;
  }, []);

  useEffect(() => {
    const element = composerElementRef.current;
    if (!element) return;
    const syncComposerClearance = () => {
      window.cancelAnimationFrame(composerResizeFrameRef.current ?? 0);
      const clearance = Math.ceil(element.getBoundingClientRect().height + 20);
      element.parentElement?.style.setProperty("--composer-clearance", `${clearance}px`);
      composerResizeFrameRef.current = window.requestAnimationFrame(() => {
        conversationScrollerRef.current?.syncLayout();
        composerResizeFrameRef.current = undefined;
      });
    };
    const observer = new ResizeObserver(syncComposerClearance);
    observer.observe(element);
    syncComposerClearance();
    return () => {
      observer.disconnect();
      window.cancelAnimationFrame(composerResizeFrameRef.current ?? 0);
    };
  }, []);

  const changeEndpoint = (raw: string) => {
    if (typeof client.setEndpoint !== "function") {
      showToast("This client does not support changing the daemon URL");
      return;
    }
    const url = raw.trim();
    if (!url) return;
    const operationGeneration = ++sessionOperationGenerationRef.current;
    currentSessionIdRef.current = "";
    setActiveSessionId("");
    setSessionReady(false);
    setSessions([]);
    setInitialization(undefined);
    setAgents([]);
    resetSessionView();
    setConnection("connecting");
    void (async () => {
      await client.setEndpoint?.(url);
      if (operationGeneration !== sessionOperationGenerationRef.current) return;
      const active = typeof client.endpoint === "function" ? String(client.endpoint()) : url;
      setEndpoint(active);
      await initializeBackend(operationGeneration);
    })().catch((error: unknown) => {
      if (operationGeneration !== sessionOperationGenerationRef.current) return;
      setConnection("disconnected");
      showToast(error instanceof Error ? error.message : "Unable to change the ACP daemon");
    });
  };

  const filteredSessions = useMemo(() => {
    const query = sessionSearch.trim().toLocaleLowerCase();
    const visible = query
      ? sessions.filter((session) =>
          `${session.title ?? ""} ${session.cwd} ${session.agentName}`
            .toLocaleLowerCase()
            .includes(query),
        )
      : sessions;
    return [...visible].sort((a, b) => {
      const timeA = Date.parse(a.updatedAt ?? "") || 0;
      const timeB = Date.parse(b.updatedAt ?? "") || 0;
      return timeB - timeA || a.sessionId.localeCompare(b.sessionId);
    });
  }, [sessionSearch, sessions]);

  const knownCwds = useMemo(() => {
    const seen = new Set<string>();
    const out: string[] = [];
    for (const s of sessions) {
      if (s.cwd && !seen.has(s.cwd)) {
        seen.add(s.cwd);
        out.push(s.cwd);
      }
    }
    return out;
  }, [sessions]);

  const activeSession = sessions.find((session) => session.sessionId === activeSessionId);
  const modeLabel = configSummary(configOptions);

  const refreshProviders = useCallback(async () => {
    if (typeof client.listProviders !== "function") return;
    try {
      setProviders(await client.listProviders());
    } catch (error: unknown) {
      showToast(error instanceof Error ? error.message : "Unable to load providers");
    }
  }, [client, showToast]);

  const refreshEcosystem = useCallback(
    async (kind: "mcp" | "skill" | "extension") => {
      if (typeof client.listEcosystem !== "function" || !activeSessionIdRef.current) {
        setEcosystemItems([]);
        return;
      }
      try {
        setEcosystemItems(await client.listEcosystem(activeSessionIdRef.current, kind));
      } catch (error: unknown) {
        showToast(error instanceof Error ? error.message : "Unable to load ecosystem items");
      }
    },
    [client, showToast],
  );

  useEffect(() => {
    if (sheet === "providers") void refreshProviders();
    if (sheet === "ecosystem") void refreshEcosystem(ecosystemTab);
  }, [ecosystemTab, refreshEcosystem, refreshProviders, sheet]);

  const loadOlderMessages = useCallback(async () => {
    if (!historyReadyRef.current || historyLoadingRef.current) return;
    if (visibleTailCount < timeline.length) {
      setVisibleTailCount((count) => Math.min(timeline.length, count + visiblePageStep));
      return;
    }
    if (historyExhaustedRef.current) return;
    if (typeof client.historyBefore !== "function") return;
    const sessionId = currentSessionIdRef.current;
    if (!sessionId) return;
    if (oldestLoadedSeqRef.current <= 1) {
      historyExhaustedRef.current = true;
      return;
    }
    historyLoadingRef.current = true;
    try {
      const page = await client.historyBefore(
        sessionId,
        oldestLoadedSeqRef.current,
        historyPageLimit,
      );
      if (sessionId !== currentSessionIdRef.current) return;
      if (!page || !Array.isArray(page.events) || page.events.length === 0 || !page.oldest) {
        historyExhaustedRef.current = true;
        return;
      }
      const items: ConversationItem[] = [];
      prependTimelineRef.current = items;
      prependTimelineKeysRef.current = new Set<string>();
      try {
        for (const ev of page.events) applySessionEvent(sessionId, ev);
      } finally {
        prependTimelineRef.current = null;
        prependTimelineKeysRef.current = null;
      }
      if (
        page.oldest > 0 &&
        (oldestLoadedSeqRef.current === 0 || page.oldest < oldestLoadedSeqRef.current)
      ) {
        oldestLoadedSeqRef.current = page.oldest;
      }
      if (items.length > 0) {
        for (const item of items) timelineKeysRef.current.add(`${item.kind}:${item.id}`);
        setTimeline((current) => [...items, ...current]);
        setVisibleTailCount((count) => count + items.length);
      }
      if (page.oldest <= 1) historyExhaustedRef.current = true;
    } catch (error: unknown) {
      if (sessionId !== currentSessionIdRef.current) return;
      showToast(error instanceof Error ? error.message : "Unable to load earlier history");
    } finally {
      if (sessionId === currentSessionIdRef.current) historyLoadingRef.current = false;
    }
  }, [applySessionEvent, client, showToast, timeline.length, visibleTailCount]);

  const selectSession = useCallback(
    (session: SessionInfo) => {
      const operationGeneration = ++sessionOperationGenerationRef.current;
      setSidebarOpen(false);
      currentSessionIdRef.current = session.sessionId;
      setActiveSessionId(session.sessionId);
      resetSessionView();
      setSessionReady(false);
      replayingRef.current = true;
      replayQueueRef.current = [];
      for (const pending of permissions.filter(
        (candidate) => candidate.request.sessionId === session.sessionId,
      )) {
        addTimelineItem("permission", requestIdKey(pending.requestId));
      }
      for (const pending of elicitations.filter(
        (candidate) =>
          "sessionId" in candidate.request && candidate.request.sessionId === session.sessionId,
      )) {
        addTimelineItem("elicitation", requestIdKey(pending.requestId));
      }
      void client
        .resumeSession({
          sessionId: session.sessionId,
          agentId: session.agentId,
          cwd: session.cwd,
          replayFrom: { type: "recent", limit: recentReplayLimit },
        })
        .then((response) => {
          if (
            operationGeneration !== sessionOperationGenerationRef.current ||
            currentSessionIdRef.current !== session.sessionId
          ) {
            return;
          }
          if (replayingRef.current) {
            replayingRef.current = false;
            const queued = replayQueueRef.current;
            replayQueueRef.current = [];
            for (const item of queued) applySessionEvent(session.sessionId, item);
            historyReadyRef.current = true;
            finishMessageStreaming();
            if (queued.length > 0) {
              setVisibleTailCount(initialVisibleItems);
              setSnapToken((token) => token + 1);
            }
          }
          setConfigOptions(response.configOptions ?? []);
          setSessionReady(true);
        })
        .catch((error: unknown) => {
          if (
            operationGeneration !== sessionOperationGenerationRef.current ||
            currentSessionIdRef.current !== session.sessionId
          ) {
            return;
          }
          replayingRef.current = false;
          replayQueueRef.current = [];
          showToast(error instanceof Error ? error.message : "Unable to resume session");
        });
    },
    [
      addTimelineItem,
      applySessionEvent,
      client,
      elicitations,
      finishMessageStreaming,
      permissions,
      resetSessionView,
    ],
  );

  const createSession = (cwd: string, agentId: AgentId) => {
    const operationGeneration = ++sessionOperationGenerationRef.current;
    setCreateError("");
    setCreatingSession(true);
    void client
      .createSession({ cwd, agentId })
      .then((response) => {
        if (operationGeneration !== sessionOperationGenerationRef.current) return;
        setCreatingSession(false);
        setSheet(null);
        setSidebarOpen(false);
        currentSessionIdRef.current = response.sessionId;
        setActiveSessionId(response.sessionId);
        resetSessionView();
        setSessions((current) =>
          current.some((session) => session.sessionId === response.sessionId)
            ? current
            : [
                {
                  sessionId: response.sessionId,
                  cwd,
                  agentId,
                  agentName: agentsRef.current.find((agent) => agent.id === agentId)?.name ?? agentId,
                  title: "Untitled session",
                  updatedAt: new Date().toISOString(),
                },
                ...current,
              ],
        );
        setConfigOptions(response.configOptions ?? []);
        setSessionReady(true);
      })
      .catch((error: unknown) => {
        if (operationGeneration !== sessionOperationGenerationRef.current) return;
        setCreatingSession(false);
        const msg = error instanceof Error ? error.message : "Unable to create session";
        setCreateError(msg);
        showToast(msg);
      });
  };

  const forkActiveSession = useCallback(async () => {
    const sessionId = activeSessionIdRef.current;
    const cwd = sessions.find((s) => s.sessionId === sessionId)?.cwd ?? "";
    if (!sessionId || !cwd || typeof client.forkSession !== "function") {
      showToast("Fork is unavailable on this backend");
      return;
    }
    try {
      const forked = await client.forkSession(sessionId, cwd);
      setSheet(null);
      const listed = await client.listSessions();
      setSessions(listed.sessions);
      const next = listed.sessions.find((s) => s.sessionId === forked.sessionId);
      if (next) {
        selectSession(next);
      }
      showToast("Forked session");
    } catch (error: unknown) {
      showToast(error instanceof Error ? error.message : "Unable to fork session");
    }
  }, [client, selectSession, showToast]);

  const compactActiveSession = useCallback(async () => {
    const sessionId = activeSessionIdRef.current;
    if (!sessionId || typeof client.compactSession !== "function") {
      showToast("Compact is unavailable on this backend");
      return;
    }
    try {
      const res = await client.compactSession(sessionId);
      setSheet(null);
      showToast(res.message || "Compaction started");
    } catch (error: unknown) {
      showToast(error instanceof Error ? error.message : "Unable to compact context");
    }
  }, [client, showToast]);

  const submitPromptText = useCallback(
    async (rawDraft: string) => {
      const draft = rawDraft.trim();
      const files = attachmentsRef.current;
      const originalSessionId = activeSessionIdRef.current;
      if ((!draft && !files.length) || !sessionReadyRef.current) return;

      if (!files.length) {
        const slashMatch = /^\/([a-zA-Z][a-zA-Z0-9_-]*)(?:\s+(.*))?$/.exec(draft);
        if (slashMatch) {
          const cmd = slashMatch[1].toLocaleLowerCase();
          const arg = (slashMatch[2] ?? "").trim();
          switch (cmd) {
            case "fork":
              await forkActiveSession();
              return;
            case "compact":
              await compactActiveSession();
              return;
            case "model":
              if (arg) {
                try {
                  const res = await client.setConfigOption({
                    sessionId: originalSessionId,
                    configId: "model",
                    type: "id",
                    value: arg,
                  });
                  setConfigOptions(res.configOptions ?? []);
                  showToast(`Model set to ${arg}`);
                } catch (error: unknown) {
                  showToast(error instanceof Error ? error.message : "Invalid model");
                }
              } else {
                setSheet("config");
              }
              return;
            case "mcp":
              setEcosystemTab("mcp");
              setSheet("ecosystem");
              return;
            case "skill":
            case "skills":
              setEcosystemTab("skill");
              setSheet("ecosystem");
              return;
            case "extension":
            case "extensions":
              setEcosystemTab("extension");
              setSheet("ecosystem");
              return;
            case "connect":
              setSheet("providers");
              return;
            case "new":
              setCreateError("");
              setSheet("create");
              return;
            case "help":
              showToast("Commands: /fork, /compact, /model [id], /mcp, /skill, /extension, /connect, /new");
              return;
            default:
              showToast(`Unknown command /${cmd}. Try /fork, /compact, /model, /mcp, /skill, /extension, /connect, /new`);
              return;
          }
        }
      }

      let text: string;
      let images: ContentBlock[];
      try {
        const imageFiles = files.filter((file) =>
          ["image/png", "image/jpeg", "image/gif", "image/webp"].includes(file.type),
        );
        images = await Promise.all(
          imageFiles.map(async (file) => {
            const bytes = new Uint8Array(await file.arrayBuffer());
            let binary = "";
            for (let i = 0; i < bytes.length; i += 32768) {
              binary += String.fromCharCode(...bytes.subarray(i, i + 32768));
            }
            return {
              type: "image" as const,
              mimeType: file.type,
              data: btoa(binary),
              name: file.name,
            };
          }),
        );
        const contents = await Promise.all(
          files
            .filter((file) => !imageFiles.includes(file))
            .map(async (file) => {
              const bytes = new Uint8Array(await file.arrayBuffer());
              if (bytes.includes(0)) throw new Error(`${file.name} is not a text file`);
              const content = new TextDecoder("utf-8", { fatal: true }).decode(bytes);
              return `Attached file: ${JSON.stringify(file.name)}\n\`\`\`\n${content}\n\`\`\``;
            }),
        );
        text =
          [draft, ...contents].filter(Boolean).join("\n\n") ||
          "Please describe the attached image.";
      } catch (error) {
        showToast(error instanceof Error ? error.message : "Unable to read attachment");
        return;
      }

      const sessionId = activeSessionIdRef.current;
      if (
        !text ||
        !sessionReadyRef.current ||
        !sessionId ||
        sessionId !== originalSessionId ||
        attachmentsRef.current !== files
      ) {
        showToast("草稿或 session 已變更，請重新傳送");
        return;
      }

      const optimisticId = createClientId();
      userEchoesRef.current.add(text);
      upsertMessage("user", { messageId: optimisticId, content: [{ type: "text", text }, ...images] }, false);
      const titleCandidate = draft.replace(/\s+/g, " ").trim().slice(0, 60);
      if (titleCandidate) {
        setSessions((current) =>
          current.map((s) =>
            s.sessionId === sessionId && (!s.title || s.title === "Untitled session")
              ? { ...s, title: titleCandidate, updatedAt: new Date().toISOString() }
              : s,
          ),
        );
      }
      setAgentState("running");
      setAttachments([]);
      void client
        .sendPrompt({ sessionId, prompt: [{ type: "text", text }, ...images] })
        .catch((error: unknown) => {
          userEchoesRef.current.remove(text);
          setAgentState("idle");
          finishMessageStreaming();
          showToast(error instanceof Error ? error.message : "Unable to send message");
        });
    },
    [client, finishMessageStreaming, showToast, upsertMessage],
  );

  const cancelActiveWork = useCallback(() => {
    setToolCalls((current) =>
      current.map((toolCall) =>
        toolCall.status === "pending" || toolCall.status === "in_progress"
          ? { ...toolCall, status: "cancelled" }
          : toolCall,
      ),
    );
    void client.cancel(activeSessionIdRef.current);
  }, [client]);

  const resolvePermission = useCallback(
    (requestId: PendingPermission["requestId"], optionId: string) => {
      void client
        .resolvePermission(requestId, { outcome: { outcome: "selected", optionId } })
        .catch((error: unknown) =>
          showToast(error instanceof Error ? error.message : "Unable to resolve permission"),
        );
    },
    [client, showToast],
  );

  const respondElicitation = useCallback(
    (requestId: PendingElicitation["requestId"], response: CreateElicitationResponse) => {
      void client
        .submitElicitation(requestId, response)
        .catch((error: unknown) =>
          showToast(error instanceof Error ? error.message : "Unable to submit elicitation"),
        );
    },
    [client, showToast],
  );

  const closeActiveSession = () => {
    if (!activeSession) return;
    sessionOperationGenerationRef.current += 1;
    setSheet(null);
    setSessionReady(false);
    setAgentState("idle");
    void client
      .closeSession({
        sessionId: activeSession.sessionId,
        agentId: activeSession.agentId,
      })
      .catch((error: unknown) =>
        showToast(error instanceof Error ? error.message : "Unable to close session"),
      );
  };

  const deleteActiveSession = () => {
    if (!activeSession) {
      return;
    }
    sessionOperationGenerationRef.current += 1;
    setSheet(null);
    setSessionReady(false);
    void client
      .deleteSession({ sessionId: activeSession.sessionId, agentId: activeSession.agentId })
      .then((response) => {
        resetSessionView();
        setSessions(response.sessions);
        const next = response.sessions[0];
        if (next) selectSession(next);
        else {
          currentSessionIdRef.current = "";
          setActiveSessionId("");
        }
      })
      .catch((error: unknown) => {
        setSessionReady(true);
        showToast(error instanceof Error ? error.message : "Unable to delete session");
      });
  };

  const updateConfig = (configId: string, type: "id" | "boolean", value: string | boolean) => {
    const request =
      type === "id" && typeof value === "string"
        ? client.setConfigOption({ sessionId: activeSessionId, configId, type, value })
        : type === "boolean" && typeof value === "boolean"
          ? client.setConfigOption({ sessionId: activeSessionId, configId, type, value })
          : undefined;
    void request
      ?.then((response) => {
        setConfigOptions(response.configOptions ?? []);
        if (configId === "model" && typeof value === "string") {
          showToast(`Model set to ${value}`);
        }
      })
      .catch((error: unknown) =>
        showToast(error instanceof Error ? error.message : "Unable to update configuration"),
      );
  };

  const visibleTimeline = useMemo(() => {
    const start = Math.max(0, timeline.length - visibleTailCount);
    return timeline.slice(start);
  }, [timeline, visibleTailCount]);

  const threadMessages = useMemo<ThreadMessageLike[]>(() => {
    const messageMap = new Map(messages.map((m) => [m.id, m]));
    const list: ThreadMessageLike[] = [];

    for (const item of visibleTimeline) {
      if (item.kind === "message") {
        const message = messageMap.get(item.id);
        if (!message) continue;
        const role = message.role === "user" ? "user" : "assistant";
        const isStreaming = Boolean(message.streaming) && agentState !== "idle";
        list.push({
          id: message.id,
          role,
          content: chatMessageToParts(message),
          ...(role === "assistant"
            ? {
                status: isStreaming
                  ? { type: "running" as const }
                  : { type: "complete" as const, reason: "stop" as const },
              }
            : {}),
        });
      } else if (item.kind === "tool") {
        list.push({
          id: `tool:${item.id}`,
          role: "assistant",
          content: [{ type: "data", name: "acp-tool", data: { toolCallId: item.id } }],
          status: { type: "complete", reason: "stop" },
        });
      } else if (item.kind === "plan") {
        list.push({
          id: `plan:${item.id}`,
          role: "assistant",
          content: [{ type: "data", name: "acp-plan", data: { planId: item.id } }],
          status: { type: "complete", reason: "stop" },
        });
      } else if (item.kind === "permission") {
        list.push({
          id: `permission:${item.id}`,
          role: "assistant",
          content: [{ type: "data", name: "acp-permission", data: { key: item.id } }],
          status: { type: "complete", reason: "stop" },
        });
      } else if (item.kind === "elicitation") {
        list.push({
          id: `elicitation:${item.id}`,
          role: "assistant",
          content: [{ type: "data", name: "acp-elicitation", data: { key: item.id } }],
          status: { type: "complete", reason: "stop" },
        });
      } else if (item.kind === "error") {
        list.push({
          id: `error:${item.id}`,
          role: "assistant",
          content: [{ type: "data", name: "acp-error", data: { errorId: item.id } }],
          status: { type: "complete", reason: "stop" },
        });
      }
    }

    for (const elicitation of elicitations) {
      if (!("sessionId" in elicitation.request)) {
        const key = requestIdKey(elicitation.requestId);
        list.push({
          id: `global-elicitation:${key}`,
          role: "assistant",
          content: [{ type: "data", name: "acp-elicitation", data: { key } }],
          status: { type: "complete", reason: "stop" },
        });
      }
    }

    return list;
  }, [agentState, elicitations, messages, visibleTimeline]);

  const hasEarlier =
    visibleTailCount < timeline.length ||
    (!historyExhaustedRef.current && historyReadyRef.current && oldestLoadedSeqRef.current > 1);

  const runtime = useExternalStoreRuntime<ThreadMessageLike>({
    messages: threadMessages,
    convertMessage: (message) => message,
    isRunning: agentState !== "idle",
    isDisabled: !sessionReady && agentState === "idle",
    hasEarlier,
    onLoadEarlier: loadOlderMessages,
    onNew: async (appendMessage: AppendMessage) => {
      const text = appendMessage.content
        .filter((part): part is { type: "text"; text: string } => part.type === "text")
        .map((part) => part.text)
        .join("\n");
      await submitPromptText(text);
    },
    onCancel: async () => {
      cancelActiveWork();
    },
  });

  const handleScrollerReady = useCallback((scroller: ConversationScroller) => {
    conversationScrollerRef.current = scroller;
  }, []);

  const sheetTool =
    sheet === "tool" && sheetToolId
      ? toolCalls.find((tool) => tool.toolCallId === sheetToolId)
      : undefined;

  return (
    <AssistantRuntimeProvider runtime={runtime}>
      <div className={["app", sidebarOpen && "sidebar-open"].filter(Boolean).join(" ")}>
        <Sidebar
          open={sidebarOpen}
          sessions={filteredSessions}
          activeSessionId={activeSessionId}
          search={sessionSearch}
          connection={connection}
          adapterSummary={
            agents.length
              ? `${agents.map((agent) => `${agent.name} · ACP v2`).join(" · ")} · ${endpoint}`
              : endpoint
          }
          onOpen={() => setSidebarOpen(true)}
          onClose={() => setSidebarOpen(false)}
          onSearch={setSessionSearch}
          onCreate={() => {
            setSidebarOpen(false);
            setCreateError("");
            setSheet("create");
          }}
          onSelect={selectSession}
          onOpenConnection={() => {
            setSidebarOpen(false);
            setSheet("connection");
          }}
        />
        <main className="main-surface">
          <Topbar
            connection={connection}
            hasSession={Boolean(activeSession)}
            agentState={agentState}
            agentName={activeSession?.agentName ?? "Agent"}
            sessionTitle={activeSession?.title ?? "Untitled session"}
            workspace={activeSession ? workspaceName(activeSession.cwd) : ""}
            usage={usage}
            onOpenSessions={() => setSidebarOpen((open) => !open)}
            onNewSession={() => {
              setCreateError("");
              setSheet("create");
            }}
            onOpenUsage={() => setSheet("usage")}
            onOpenSettings={() => setSheet("session")}
          />
          {connection !== "ready" && (
            <div className={`connection-banner ${connection}`} role="status">
              <span>
                {connection === "connecting"
                  ? `Connecting to rla daemon (${endpoint})…`
                  : `Daemon disconnected (${endpoint}) — auto-reconnecting…`}
              </span>
              <button
                type="button"
                className="sheet-link-btn"
                onClick={() => setSheet("connection")}
              >
                Endpoint
              </button>
            </div>
          )}
          <Conversation
            agentState={agentState}
            snapToken={snapToken}
            messages={messages}
            errors={errors}
            plans={plans}
            toolCalls={toolCalls}
            terminals={terminals}
            permissions={permissions}
            elicitations={elicitations}
            onScrollerReady={handleScrollerReady}
            onLoadOlder={hasEarlier ? loadOlderMessages : undefined}
            onOpenMobileTool={(toolCallId) => {
              setSheetToolId(toolCallId);
              setSheet("tool");
            }}
            onResolvePermission={resolvePermission}
            onRespondElicitation={respondElicitation}
          />
          <Composer
            connection={connection}
            modalOpen={sheet !== null}
            agentState={agentState}
            sessionReady={sessionReady}
            modeLabel={modeLabel}
            onSubmitAttachmentsOnly={() => void submitPromptText("")}
            onCancel={cancelActiveWork}
            attachments={attachments}
            onAttach={(files) => {
              const combined = [...attachments, ...files];
              const images = combined.filter((file) =>
                ["image/png", "image/jpeg", "image/gif", "image/webp"].includes(file.type),
              );
              const textFiles = combined.filter((file) => !images.includes(file));
              if (combined.some((file) => file.type.startsWith("image/") && !images.includes(file))) {
                showToast("圖片僅支援 PNG、JPEG、GIF、WebP");
                return;
              }
              if (
                combined.length > 10 ||
                textFiles.some((file) => file.size > 256 * 1024) ||
                textFiles.reduce((sum, file) => sum + file.size, 0) > 512 * 1024 ||
                images.reduce((sum, file) => sum + file.size, 0) > 4 * 1024 * 1024
              ) {
                showToast(
                  "最多 10 個附件；圖片總計上限 4 MB，文字檔單檔 256 KB、總計 512 KB",
                );
                return;
              }
              setAttachments(combined);
            }}
            onRemoveAttachment={(index) =>
              setAttachments(attachments.filter((_, i) => i !== index))
            }
            onOpenConfig={() => setSheet("config")}
            onComposerRef={setComposerRef}
          />
          <div className="sidebar-edge-light" aria-hidden="true" />
          <button
            className="main-scrim"
            type="button"
            aria-label="Close sessions"
            onClick={() => setSidebarOpen(false)}
          />
        </main>
        <AppSheet
          kind={sheet === "tool" && !sheetTool ? null : sheet}
          initialization={initialization}
          connection={connection}
          agents={agents}
          configOptions={configOptions}
          usage={usage}
          toolCall={sheetTool}
          terminals={terminals}
          defaultCwd={activeSession?.cwd ?? knownCwds[0] ?? (initialization as { defaultCwd?: string } | null)?.defaultCwd ?? ""}
          knownCwds={knownCwds}
          createError={createError}
          creatingSession={creatingSession}
          defaultAgentId={activeSession?.agentId ?? agents[0]?.id ?? "rla"}
          hasActiveSession={Boolean(activeSession)}
          activeSessionTitle={activeSession?.title ?? "Untitled session"}
          clientSupportsFormElicitation
          endpoint={endpoint}
          onConnectEndpoint={typeof client.setEndpoint === "function" ? changeEndpoint : undefined}
          onClose={() => {
            setSheet(null);
            setSheetToolId(null);
          }}
          onOpenSheet={(nextKind) => setSheet(nextKind)}
          onConfigChange={updateConfig}
          onCreateSession={createSession}
          onDeleteSession={deleteActiveSession}
          onCloseSession={closeActiveSession}
          onForkSession={() => void forkActiveSession()}
          onCompactSession={() => void compactActiveSession()}
          providers={providers}
          onConnectProvider={async (params) => {
            if (typeof client.connectProvider !== "function") return;
            await client.connectProvider(params);
            await refreshProviders();
            showToast(`Connected ${params.id}`);
          }}
          onRemoveProvider={async (id) => {
            if (typeof client.removeProvider !== "function") return;
            await client.removeProvider(id);
            await refreshProviders();
            showToast(`Removed ${id}`);
          }}
          ecosystemTab={ecosystemTab}
          onChangeEcosystemTab={setEcosystemTab}
          ecosystemItems={ecosystemItems}
          onToggleEcosystem={async (item) => {
            if (typeof client.manageEcosystem !== "function" || !activeSessionId) return;
            const res = await client.manageEcosystem({
              sessionId: activeSessionId,
              kind: item.kind,
              action: "toggle",
              name: item.name,
              enabled: !item.enabled,
              confirmed: true,
            });
            if (res.warning) showToast(res.warning);
            await refreshEcosystem(ecosystemTab);
          }}
          onRemoveEcosystem={async (item) => {
            if (typeof client.manageEcosystem !== "function" || !activeSessionId) return;
            await client.manageEcosystem({
              sessionId: activeSessionId,
              kind: item.kind,
              action: "remove",
              name: item.name,
              confirmed: true,
            });
            await refreshEcosystem(ecosystemTab);
            showToast(`Deleted ${item.name}`);
          }}
          onAddEcosystem={async (params) => {
            if (typeof client.manageEcosystem !== "function" || !activeSessionId) return;
            const res = await client.manageEcosystem({
              sessionId: activeSessionId,
              kind: params.kind,
              action: params.kind === "mcp" ? "connect" : "install",
              name: params.name,
              transport: params.transport,
              source: params.source,
              confirmed: true,
            });
            if (res.warning) showToast(res.warning);
            await refreshEcosystem(ecosystemTab);
          }}
        />
        <div className={["toast", toastVisible && "show"].filter(Boolean).join(" ")} role="status">
          {toast}
        </div>
      </div>
    </AssistantRuntimeProvider>
  );
};
