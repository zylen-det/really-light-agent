import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import type { FC } from "react";
import {
  AssistantRuntimeProvider,
  useExternalStoreRuntime,
} from "@assistant-ui/react";
import type { AppendMessage, ThreadMessageLike } from "@assistant-ui/react";
import { createClientId } from "./lib/client-id";
import { MessageSegments } from "./lib/message-segments";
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
  InitializeResponse,
  PendingElicitation,
  PendingPermission,
  PlanEntry,
  PlanView,
  SessionConfigOption,
  SessionInfo,
  SessionUpdate,
  TerminalView,
  ToolCallContent,
  ToolCallUpdate,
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

type MessageUpdate = { messageId: string; content?: ContentBlock[] | null };
type MessageChunk = { messageId: string; content: ContentBlock };
type PlanItemsUpdate = { plan: { type: "items"; planId: string; entries: PlanEntry[] } };
type ToolContentChunk = { toolCallId: string; content: ToolCallContent };

const decodeBase64 = (value: string) => {
  const binary = window.atob(value);
  return Uint8Array.from(binary, (character) => character.charCodeAt(0));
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
  const [attachments, setAttachments] = useState<File[]>([]);
  const [timeline, setTimeline] = useState<ConversationItem[]>([]);
  const [messages, setMessages] = useState<ChatMessage[]>([]);
  const [errors, setErrors] = useState<AgentError[]>([]);
  const [plans, setPlans] = useState<PlanView[]>([]);
  const [toolCalls, setToolCalls] = useState<ToolCallUpdate[]>([]);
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
  const messageSegmentsRef = useRef(new MessageSegments());
  const historyMessageSegmentsRef = useRef(new MessageSegments());
  const userEchoesRef = useRef(new UserEchoes());
  const currentSessionIdRef = useRef("");
  const sessionOperationGenerationRef = useRef(0);
  const oldestLoadedSeqRef = useRef(0);
  const historyReadyRef = useRef(false);
  const historyLoadingRef = useRef(false);
  const historyExhaustedRef = useRef(false);
  const replayingRef = useRef(false);
  const replayQueueRef = useRef<SessionUpdate[]>([]);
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
    oldestLoadedSeqRef.current = 0;
    historyReadyRef.current = false;
    historyLoadingRef.current = false;
    historyExhaustedRef.current = false;
    replayingRef.current = false;
    replayQueueRef.current = [];
    prependTimelineRef.current = null;
    prependTimelineKeysRef.current = null;
    messageSegmentsRef.current.reset();
    historyMessageSegmentsRef.current.reset();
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

  const activeMessageSegments = () =>
    prependTimelineRef.current ? historyMessageSegmentsRef.current : messageSegmentsRef.current;

  const upsertMessage = useCallback(
    (role: ChatMessage["role"], update: MessageUpdate | MessageChunk, append: boolean) => {
      // React may run the updater after the history page has finished applying.
      const historical = prependTimelineRef.current !== null;
      const streaming = append && !historical && !replayingRef.current;
      const messageId = activeMessageSegments().message(role, update.messageId);
      addTimelineItem("message", messageId);
      setMessages((current) => {
        const index = current.findIndex((message) => message.id === messageId);
        const existing = index >= 0 ? current[index] : { id: messageId, role, content: [] };
        let content: ContentBlock[];
        if (!append) {
          content =
            (update as MessageUpdate).content === undefined
              ? existing.content
              : (update as MessageUpdate).content ?? [];
        } else {
          const chunk = (update as MessageChunk).content;
          const chunks = Array.isArray(chunk)
            ? (chunk as ContentBlock[])
            : [chunk as ContentBlock];
          content = [...existing.content];
          for (const block of chunks) {
            const isText =
              block?.type === "text" && typeof (block as { text?: unknown }).text === "string";
            const last = content.at(-1);
            const lastIsText =
              last?.type === "text" && typeof (last as { text?: unknown }).text === "string";
            if (isText && lastIsText) {
              content[content.length - 1] = {
                ...(last as ContentBlock),
                text:
                  String((last as { text: string }).text) +
                  String((block as { text: string }).text),
              } as ContentBlock;
            } else {
              content.push(block);
            }
          }
        }
        const next = {
          ...existing,
          role,
          content,
          streaming,
        };
        if (index < 0) {
          const settled = !historical && current.some((message) => message.streaming)
            ? current.map((message) => (message.streaming ? { ...message, streaming: false } : message))
            : current;
          return [...settled, next];
        }
        return current.map((message, position) => (position === index ? next : message));
      });
    },
    [addTimelineItem, finishMessageStreaming],
  );

  const upsertToolCall = useCallback(
    (patch: ToolCallUpdate) => {
      activeMessageSegments().tool(patch.toolCallId);
      addTimelineItem("tool", patch.toolCallId);
      if (!prependTimelineRef.current) finishMessageStreaming();
      setToolCalls((current) => {
        const existing = current.find((toolCall) => toolCall.toolCallId === patch.toolCallId) ?? {
          toolCallId: patch.toolCallId,
        };
        const next: ToolCallUpdate = {
          ...existing,
          ...patch,
          rawInput:
            (patch as { rawInput?: unknown }).rawInput ??
            (existing as { rawInput?: unknown }).rawInput,
          title: patch.title === null ? undefined : patch.title ?? existing.title,
          kind: patch.kind === null ? undefined : patch.kind ?? existing.kind,
          status: patch.status === null ? undefined : patch.status ?? existing.status,
          content: patch.content === null ? [] : patch.content ?? existing.content,
          locations: patch.locations === null ? [] : patch.locations ?? existing.locations,
        };
        return current.some((toolCall) => toolCall.toolCallId === patch.toolCallId)
          ? current.map((toolCall) => (toolCall.toolCallId === patch.toolCallId ? next : toolCall))
          : [...current, next];
      });
    },
    [addTimelineItem, finishMessageStreaming],
  );

  const appendToolContent = useCallback(
    (chunk: ToolContentChunk) => {
      activeMessageSegments().tool(chunk.toolCallId);
      addTimelineItem("tool", chunk.toolCallId);
      setToolCalls((current) =>
        current.some((toolCall) => toolCall.toolCallId === chunk.toolCallId)
          ? current.map((toolCall) =>
              toolCall.toolCallId === chunk.toolCallId
                ? { ...toolCall, content: [...(toolCall.content ?? []), chunk.content] }
                : toolCall,
            )
          : [{ toolCallId: chunk.toolCallId, content: [chunk.content] }, ...current],
      );
    },
    [addTimelineItem, finishMessageStreaming],
  );

  const applySessionUpdate = useCallback(
    (sessionId: string, update: SessionUpdate) => {
      if (prependTimelineRef.current) {
        switch (update.sessionUpdate) {
          case "session_info_update":
          case "state_update":
          case "config_option_update":
          case "replay_complete":
            return;
        }
      }
      if (update.sessionUpdate === "session_info_update") {
        const patch = update as { title?: string | null; updatedAt?: string | null };
        setSessions((current) =>
          current.map((session) =>
            session.sessionId === sessionId
              ? {
                  ...session,
                  title: patch.title === undefined ? session.title : patch.title,
                  updatedAt: patch.updatedAt === undefined ? session.updatedAt : patch.updatedAt,
                }
              : session,
          ),
        );
      }
      if (sessionId !== currentSessionIdRef.current) return;

      if (replayingRef.current) {
        if (update.sessionUpdate === "replay_complete") {
          replayingRef.current = false;
          const queued = replayQueueRef.current;
          replayQueueRef.current = [];
          for (const item of queued) applySessionUpdate(sessionId, item);
          historyReadyRef.current = true;
          finishMessageStreaming();
          setVisibleTailCount(initialVisibleItems);
          setSnapToken((token) => token + 1);
          return;
        }
        replayQueueRef.current.push(update);
        return;
      }

      const seq = (update as { seq?: unknown }).seq;
      if (
        typeof seq === "number" &&
        seq > 0 &&
        (oldestLoadedSeqRef.current === 0 || seq < oldestLoadedSeqRef.current)
      ) {
        oldestLoadedSeqRef.current = seq;
      }

      if (update.sessionUpdate === "replay_complete") {
        historyReadyRef.current = true;
        finishMessageStreaming();
        setSnapToken((token) => token + 1);
        return;
      }

      switch (update.sessionUpdate) {
        case "user_message": {
          const message = update as MessageUpdate;
          if (!userEchoesRef.current.suppress(message.messageId, textOfContent(message.content ?? []))) {
            upsertMessage("user", message, false);
          }
          break;
        }
        case "agent_message":
          upsertMessage("assistant", update as MessageUpdate, false);
          break;
        case "agent_thought":
          upsertMessage("thought", update as MessageUpdate, false);
          break;
        case "user_message_chunk": {
          const chunk = update as MessageChunk;
          const content = Array.isArray(chunk.content) ? chunk.content : [chunk.content];
          if (!userEchoesRef.current.suppress(chunk.messageId, textOfContent(content))) {
            upsertMessage("user", chunk, true);
          }
          break;
        }
        case "agent_message_chunk":
          upsertMessage("assistant", update as MessageChunk, true);
          break;
        case "agent_thought_chunk":
          upsertMessage("thought", update as MessageChunk, true);
          break;
        case "state_update": {
          const state = (update as { state: string }).state;
          if (state === "idle" || state === "running" || state === "requires_action") {
            setAgentState(state);
          }
          if (state === "idle") {
            setMessages((current) => current.map((message) => ({ ...message, streaming: false })));
          }
          break;
        }
        case "plan_update": {
          const plan = (update as PlanItemsUpdate).plan;
          if (plan.type === "items") {
            addTimelineItem("plan", plan.planId);
            setPlans((current) =>
              current.some((candidate) => candidate.planId === plan.planId)
                ? current.map((candidate) =>
                    candidate.planId === plan.planId
                      ? { planId: plan.planId, entries: plan.entries }
                      : candidate,
                  )
                : [...current, { planId: plan.planId, entries: plan.entries }],
            );
          }
          break;
        }
        case "tool_call_update":
          upsertToolCall(update as ToolCallUpdate);
          break;
        case "tool_call_content_chunk":
          appendToolContent(update as ToolContentChunk);
          break;
        case "terminal_update": {
          const patch = update as {
            terminalId: string;
            command?: string | null;
            cwd?: string | null;
            output?: { data: string } | null;
            exitStatus?: { exitCode?: number | null; signal?: string | null } | null;
          };
          setTerminals((current) => {
            const existing = current.find(
              (terminal) => terminal.terminalId === patch.terminalId,
            ) ?? { terminalId: patch.terminalId, output: "" };
            const streamFinished = patch.exitStatus !== undefined && patch.exitStatus !== null;
            let output = patch.output === null ? "" : existing.output;
            if (patch.output === null) terminalDecodersRef.current.delete(patch.terminalId);
            if (patch.output) {
              const decoder = new TextDecoder();
              output = decoder.decode(decodeBase64(patch.output.data), { stream: !streamFinished });
              if (streamFinished) terminalDecodersRef.current.delete(patch.terminalId);
              else terminalDecodersRef.current.set(patch.terminalId, decoder);
            } else if (streamFinished) {
              output += terminalDecodersRef.current.get(patch.terminalId)?.decode() ?? "";
              terminalDecodersRef.current.delete(patch.terminalId);
            }
            const next: TerminalView = {
              ...existing,
              command: patch.command === null ? undefined : patch.command ?? existing.command,
              cwd: patch.cwd === null ? undefined : patch.cwd ?? existing.cwd,
              output,
              exitCode:
                patch.exitStatus === null
                  ? undefined
                  : patch.exitStatus?.exitCode ?? existing.exitCode,
              signal:
                patch.exitStatus === null
                  ? undefined
                  : patch.exitStatus?.signal ?? existing.signal,
            };
            return current.some((terminal) => terminal.terminalId === patch.terminalId)
              ? current.map((terminal) =>
                  terminal.terminalId === patch.terminalId ? next : terminal,
                )
              : [...current, next];
          });
          break;
        }
        case "terminal_output_chunk": {
          const chunk = update as { terminalId: string; data: string };
          const decoder = terminalDecodersRef.current.get(chunk.terminalId) ?? new TextDecoder();
          terminalDecodersRef.current.set(chunk.terminalId, decoder);
          const text = decoder.decode(decodeBase64(chunk.data), { stream: true });
          setTerminals((current) =>
            current.some((terminal) => terminal.terminalId === chunk.terminalId)
              ? current.map((terminal) =>
                  terminal.terminalId === chunk.terminalId
                    ? { ...terminal, output: terminal.output + text }
                    : terminal,
                )
              : [...current, { terminalId: chunk.terminalId, output: text }],
          );
          break;
        }
        case "config_option_update":
          setConfigOptions(
            (update as { configOptions: SessionConfigOption[] }).configOptions,
          );
          break;
        case "usage_update":
          setUsage(update as UsageUpdate);
          break;
      }
    },
    [
      addTimelineItem,
      appendToolContent,
      finishMessageStreaming,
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
        case "session.update":
          applySessionUpdate(event.notification.sessionId, event.notification.update);
          break;
        case "agent.error":
          if (event.error.sessionId === currentSessionIdRef.current) {
            addTimelineItem("error", event.error.errorId);
            setErrors((current) =>
              current.some((error) => error.errorId === event.error.errorId)
                ? current
                : [...current, event.error],
            );
          }
          showToast(event.error.message);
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
    [addTimelineItem, applySessionUpdate, showToast],
  );

  const initializeBackend = useCallback(
    async (operationGeneration: number) => {
      const initialized = await client.initialize({
        protocolVersion: 2,
        info: { name: "rla-webui", title: "Really Light Agent Web UI", version: "0.1.0" },
        capabilities: { elicitation: { form: {} } },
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
        additionalDirectories: first.additionalDirectories,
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
        for (const item of queued) applySessionUpdate(first.sessionId, item);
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
    [applySessionUpdate, client, finishMessageStreaming],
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

  const activeSession = sessions.find((session) => session.sessionId === activeSessionId);
  const modeLabel = configSummary(configOptions);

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
      if (!page || !Array.isArray(page.updates) || page.updates.length === 0 || !page.oldest) {
        historyExhaustedRef.current = true;
        return;
      }
      const items: ConversationItem[] = [];
      prependTimelineRef.current = items;
      prependTimelineKeysRef.current = new Set<string>();
      try {
        for (const update of page.updates) applySessionUpdate(sessionId, update);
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
  }, [applySessionUpdate, client, showToast, timeline.length, visibleTailCount]);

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
          additionalDirectories: session.additionalDirectories,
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
            for (const item of queued) applySessionUpdate(session.sessionId, item);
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
      applySessionUpdate,
      client,
      elicitations,
      finishMessageStreaming,
      permissions,
      resetSessionView,
    ],
  );

  const createSession = (cwd: string, agentId: AgentId) => {
    const operationGeneration = ++sessionOperationGenerationRef.current;
    setSheet(null);
    setSidebarOpen(false);
    setSessionReady(false);
    void client
      .createSession({ cwd, agentId })
      .then((response) => {
        if (operationGeneration !== sessionOperationGenerationRef.current) return;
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
      .catch((error: unknown) =>
        showToast(error instanceof Error ? error.message : "Unable to create session"),
      );
  };

  const submitPromptText = useCallback(
    async (rawDraft: string) => {
      const draft = rawDraft.trim();
      const files = attachmentsRef.current;
      const originalSessionId = activeSessionIdRef.current;
      if ((!draft && !files.length) || !sessionReadyRef.current) return;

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
    if (
      !activeSession ||
      !window.confirm(`Delete “${activeSession.title ?? "Untitled session"}”? This cannot be undone.`)
    ) {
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
      ?.then((response) => setConfigOptions(response.configOptions))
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
            agentState={agentState}
            agentName={activeSession?.agentName ?? "Agent"}
            sessionTitle={activeSession?.title ?? "Untitled session"}
            workspace={workspaceName(activeSession?.cwd)}
            usage={usage}
            onOpenSessions={() => setSidebarOpen((open) => !open)}
            onOpenUsage={() => setSheet("usage")}
            onOpenSettings={() => setSheet("session")}
          />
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
          defaultCwd={activeSession?.cwd ?? ""}
          defaultAgentId={activeSession?.agentId ?? agents[0]?.id ?? "rla"}
          clientSupportsFormElicitation
          endpoint={endpoint}
          onConnectEndpoint={typeof client.setEndpoint === "function" ? changeEndpoint : undefined}
          onClose={() => {
            setSheet(null);
            setSheetToolId(null);
          }}
          onConfigChange={updateConfig}
          onCreateSession={createSession}
          onDeleteSession={deleteActiveSession}
          onCloseSession={closeActiveSession}
        />
        <div className={["toast", toastVisible && "show"].filter(Boolean).join(" ")} role="status">
          {toast}
        </div>
      </div>
    </AssistantRuntimeProvider>
  );
};
