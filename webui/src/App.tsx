import { createSignal, onSettled, untrack } from "solid-js";
import type { Component } from "solid-js";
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
import { DownIcon } from "./components/Icons";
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

// Initial session load replays only the tail; older turns are fetched when the
// user scrolls above the loaded window.
const recentReplayLimit = 80;
const historyPageLimit = 80;

const workspaceName = (cwd?: string) => cwd?.split("/").filter(Boolean).at(-1) ?? "workspace";

export const App: Component<AppProps> = (props) => {
  const client = untrack(() => props.client);
  const [connection, setConnection] = createSignal<ConnectionState>("connecting");
  const [endpoint, setEndpoint] = createSignal(typeof client.endpoint === "function" ? String(client.endpoint()) : "ws://127.0.0.1:8788");
  const [initialization, setInitialization] = createSignal<InitializeResponse>();
  const [agentState, setAgentState] = createSignal<AgentState>("idle");
  const [sessionReady, setSessionReady] = createSignal(false);
  const [agents, setAgents] = createSignal<AgentInfo[]>([]);
  const [sessions, setSessions] = createSignal<SessionInfo[]>([]);
  const [activeSessionId, setActiveSessionId] = createSignal("");
  const [sessionSearch, setSessionSearch] = createSignal("");
  const [sidebarOpen, setSidebarOpen] = createSignal(false);
  const [sheet, setSheet] = createSignal<SheetKind>(null);
  const [prompt, setPrompt] = createSignal("");
  const [attachments, setAttachments] = createSignal<File[]>([]);
  const [timeline, setTimeline] = createSignal<ConversationItem[]>([]);
  const [messages, setMessages] = createSignal<ChatMessage[]>([]);
  const [errors, setErrors] = createSignal<AgentError[]>([]);
  const [plans, setPlans] = createSignal<PlanView[]>([]);
  const [toolCalls, setToolCalls] = createSignal<ToolCallUpdate[]>([]);
  const [terminals, setTerminals] = createSignal<TerminalView[]>([]);
  const [permissions, setPermissions] = createSignal<PendingPermission[]>([]);
  const [elicitations, setElicitations] = createSignal<PendingElicitation[]>([]);
  const [configOptions, setConfigOptions] = createSignal<SessionConfigOption[]>([]);
  const [usage, setUsage] = createSignal<UsageUpdate>();
  const [toast, setToast] = createSignal("");
  const [toastVisible, setToastVisible] = createSignal(false);
  const [showScrollToBottom, setShowScrollToBottom] = createSignal(false);
  const terminalDecoders = new Map<string, TextDecoder>();
  const timelineKeys = new Set<string>();
  const messageSegments = new MessageSegments();
  const historyMessageSegments = new MessageSegments();
  const userEchoes = new UserEchoes();
  let currentSessionId = "";
  let sessionOperationGeneration = 0;
  let oldestLoadedSeq = 0;
  let historyReady = false;
  let historyLoading = false;
  let historyExhausted = false;
  let prependTimeline: ConversationItem[] | null = null;
  let prependTimelineKeys: Set<string> | null = null;
  let conversationScroller: ConversationScroller | undefined;
  let composerElement!: HTMLElement;
  let composerResizeFrame: number | undefined;
  let toastTimer: number | undefined;

  const showToast = (message: string) => {
    window.clearTimeout(toastTimer);
    setToast(message);
    setToastVisible(true);
    toastTimer = window.setTimeout(() => setToastVisible(false), 1450);
  };

  const finishMessageStreaming = () => {
    setMessages((current) => current.some((message) => message.streaming)
      ? current.map((message) => ({ ...message, streaming: false }))
      : current);
  };

  const resetSessionView = () => {
    conversationScroller?.reset();
    setShowScrollToBottom(false);
    setAgentState("idle");
    setTimeline([]);
    setMessages([]);
    setErrors([]);
    setPlans([]);
    setToolCalls([]);
    setTerminals([]);
    setUsage(undefined);
    setConfigOptions([]);
    terminalDecoders.clear();
    timelineKeys.clear();
    oldestLoadedSeq = 0;
    historyReady = false;
    historyLoading = false;
    historyExhausted = false;
    prependTimeline = null;
    prependTimelineKeys = null;
    messageSegments.reset();
    historyMessageSegments.reset();
    userEchoes.reset();
  };

  const addTimelineItem = (kind: ConversationItem["kind"], id: string) => {
    const key = `${kind}:${id}`;
    if (timelineKeys.has(key)) return;
    if (prependTimeline) {
      if (prependTimelineKeys?.has(key)) return;
      prependTimelineKeys?.add(key);
      prependTimeline.push({ kind, id } as ConversationItem);
      return;
    }
    timelineKeys.add(key);
    setTimeline((current) => [...current, { kind, id } as ConversationItem]);
  };

  const activeMessageSegments = () => prependTimeline ? historyMessageSegments : messageSegments;

  const textOfContent = (content: ContentBlock[] | undefined) => (content ?? [])
    .filter((block) => block.type === "text" && typeof (block as { text?: unknown }).text === "string")
    .map((block) => String((block as { text: string }).text))
    .join("");

  const upsertMessage = (role: ChatMessage["role"], update: MessageUpdate | MessageChunk, append: boolean) => {
    const messageId = activeMessageSegments().message(role, update.messageId);
    addTimelineItem("message", messageId);
    setMessages((current) => {
      const index = current.findIndex((message) => message.id === messageId);
      const existing = index >= 0 ? current[index] : { id: messageId, role, content: [] };
      let content: ContentBlock[];
      if (!append) {
        content = (update as MessageUpdate).content === undefined
          ? existing.content
          : (update as MessageUpdate).content ?? [];
      } else {
        // Streaming chunks: merge consecutive text into a single block so the
        // UI updates one <p> instead of growing hundreds of blocks per turn.
        const chunk = (update as MessageChunk).content;
        const chunks = Array.isArray(chunk) ? chunk as ContentBlock[] : [chunk as ContentBlock];
        content = [...existing.content];
        for (const block of chunks) {
          const isText = block?.type === "text" && typeof (block as { text?: unknown }).text === "string";
          const last = content.at(-1);
          const lastIsText = last?.type === "text" && typeof (last as { text?: unknown }).text === "string";
          if (isText && lastIsText) {
            content[content.length - 1] = { ...(last as ContentBlock), text: String((last as { text: string }).text) + String((block as { text: string }).text) } as ContentBlock;
          } else {
            content.push(block);
          }
        }
      }
      const next = { ...existing, role, content, streaming: append };
      return index < 0 ? [...current, next] : current.map((message, position) => position === index ? next : message);
    });
  };

  const upsertToolCall = (patch: ToolCallUpdate) => {
    activeMessageSegments().tool(patch.toolCallId);
    addTimelineItem("tool", patch.toolCallId);
    setToolCalls((current) => {
      const existing = current.find((toolCall) => toolCall.toolCallId === patch.toolCallId) ?? { toolCallId: patch.toolCallId };
      const next: ToolCallUpdate = {
        ...existing,
        ...patch,
        rawInput: (patch as { rawInput?: unknown }).rawInput ?? (existing as { rawInput?: unknown }).rawInput,
        title: patch.title === null ? undefined : patch.title ?? existing.title,
        kind: patch.kind === null ? undefined : patch.kind ?? existing.kind,
        status: patch.status === null ? undefined : patch.status ?? existing.status,
        content: patch.content === null ? [] : patch.content ?? existing.content,
        locations: patch.locations === null ? [] : patch.locations ?? existing.locations,
      };
      return current.some((toolCall) => toolCall.toolCallId === patch.toolCallId)
        ? current.map((toolCall) => toolCall.toolCallId === patch.toolCallId ? next : toolCall)
        : [...current, next];
    });
  };

  const appendToolContent = (chunk: ToolContentChunk) => {
    activeMessageSegments().tool(chunk.toolCallId);
    addTimelineItem("tool", chunk.toolCallId);
    setToolCalls((current) => current.some((toolCall) => toolCall.toolCallId === chunk.toolCallId)
      ? current.map((toolCall) => toolCall.toolCallId === chunk.toolCallId
        ? { ...toolCall, content: [...(toolCall.content ?? []), chunk.content] }
        : toolCall)
      : [{ toolCallId: chunk.toolCallId, content: [chunk.content] }, ...current]);
  };

  const applySessionUpdate = (sessionId: string, update: SessionUpdate) => {
    if (update.sessionUpdate === "session_info_update") {
      const patch = update as { title?: string | null; updatedAt?: string | null };
      setSessions((current) => current.map((session) => session.sessionId === sessionId ? {
        ...session,
        title: patch.title === undefined ? session.title : patch.title,
        updatedAt: patch.updatedAt === undefined ? session.updatedAt : patch.updatedAt,
      } : session));
    }
    if (sessionId !== currentSessionId) return;

    const seq = (update as { seq?: unknown }).seq;
    if (typeof seq === "number" && seq > 0 && (oldestLoadedSeq === 0 || seq < oldestLoadedSeq)) {
      oldestLoadedSeq = seq;
    }

    if (update.sessionUpdate === "replay_complete") {
      historyReady = true;
      finishMessageStreaming();
      conversationScroller?.scrollToLatest("auto");
      window.requestAnimationFrame(() => conversationScroller?.scrollToLatest("auto"));
      return;
    }

    switch (update.sessionUpdate) {
      case "user_message": {
        const message = update as MessageUpdate;
        if (!userEchoes.suppress(message.messageId, textOfContent(message.content ?? []))) upsertMessage("user", message, false);
        break;
      }
      case "agent_message": upsertMessage("assistant", update as MessageUpdate, false); break;
      case "agent_thought": upsertMessage("thought", update as MessageUpdate, false); break;
      case "user_message_chunk": {
        const chunk = update as MessageChunk;
        const content = Array.isArray(chunk.content) ? chunk.content : [chunk.content];
        if (!userEchoes.suppress(chunk.messageId, textOfContent(content))) upsertMessage("user", chunk, true);
        break;
      }
      case "agent_message_chunk": upsertMessage("assistant", update as MessageChunk, true); break;
      case "agent_thought_chunk": upsertMessage("thought", update as MessageChunk, true); break;
      case "state_update": {
        const state = (update as { state: string }).state;
        if (state === "idle" || state === "running" || state === "requires_action") setAgentState(state);
        if (state === "idle") setMessages((current) => current.map((message) => ({ ...message, streaming: false })));
        break;
      }
      case "plan_update": {
        const plan = (update as PlanItemsUpdate).plan;
        if (plan.type === "items") {
          addTimelineItem("plan", plan.planId);
          setPlans((current) => current.some((candidate) => candidate.planId === plan.planId)
            ? current.map((candidate) => candidate.planId === plan.planId ? { planId: plan.planId, entries: plan.entries } : candidate)
            : [...current, { planId: plan.planId, entries: plan.entries }]);
        }
        break;
      }
      case "tool_call_update": upsertToolCall(update as ToolCallUpdate); break;
      case "tool_call_content_chunk": appendToolContent(update as ToolContentChunk); break;
      case "terminal_update": {
        const patch = update as {
          terminalId: string;
          command?: string | null;
          cwd?: string | null;
          output?: { data: string } | null;
          exitStatus?: { exitCode?: number | null; signal?: string | null } | null;
        };
        setTerminals((current) => {
          const existing = current.find((terminal) => terminal.terminalId === patch.terminalId) ?? { terminalId: patch.terminalId, output: "" };
          const streamFinished = patch.exitStatus !== undefined && patch.exitStatus !== null;
          let output = patch.output === null ? "" : existing.output;
          if (patch.output === null) terminalDecoders.delete(patch.terminalId);
          if (patch.output) {
            const decoder = new TextDecoder();
            output = decoder.decode(decodeBase64(patch.output.data), { stream: !streamFinished });
            if (streamFinished) terminalDecoders.delete(patch.terminalId);
            else terminalDecoders.set(patch.terminalId, decoder);
          } else if (streamFinished) {
            output += terminalDecoders.get(patch.terminalId)?.decode() ?? "";
            terminalDecoders.delete(patch.terminalId);
          }
          const next: TerminalView = {
            ...existing,
            command: patch.command === null ? undefined : patch.command ?? existing.command,
            cwd: patch.cwd === null ? undefined : patch.cwd ?? existing.cwd,
            output,
            exitCode: patch.exitStatus === null ? undefined : patch.exitStatus?.exitCode ?? existing.exitCode,
            signal: patch.exitStatus === null ? undefined : patch.exitStatus?.signal ?? existing.signal,
          };
          return current.some((terminal) => terminal.terminalId === patch.terminalId)
            ? current.map((terminal) => terminal.terminalId === patch.terminalId ? next : terminal)
            : [...current, next];
        });
        break;
      }
      case "terminal_output_chunk": {
        const chunk = update as { terminalId: string; data: string };
        const decoder = terminalDecoders.get(chunk.terminalId) ?? new TextDecoder();
        terminalDecoders.set(chunk.terminalId, decoder);
        const text = decoder.decode(decodeBase64(chunk.data), { stream: true });
        setTerminals((current) => current.some((terminal) => terminal.terminalId === chunk.terminalId)
          ? current.map((terminal) => terminal.terminalId === chunk.terminalId ? { ...terminal, output: terminal.output + text } : terminal)
          : [...current, { terminalId: chunk.terminalId, output: text }]);
        break;
      }
      case "config_option_update": setConfigOptions((update as { configOptions: SessionConfigOption[] }).configOptions); break;
      case "usage_update": setUsage(update as UsageUpdate); break;
    }
  };

  const handleEvent = (event: AcpEvent) => {
    switch (event.type) {
      case "connection.changed": setConnection(event.state); break;
      case "sessions.changed": setSessions(event.response.sessions); break;
      case "session.update": applySessionUpdate(event.notification.sessionId, event.notification.update); break;
      case "agent.error":
        if (event.error.sessionId === currentSessionId) {
          addTimelineItem("error", event.error.errorId);
          setErrors((current) => current.some((error) => error.errorId === event.error.errorId)
            ? current
            : [...current, event.error]);
        }
        showToast(event.error.message);
        break;
      case "permission.requested":
        if (event.request.sessionId === currentSessionId) addTimelineItem("permission", requestIdKey(event.requestId));
        setPermissions((current) => current.some((permission) => permission.requestId === event.requestId)
          ? current.map((permission) => permission.requestId === event.requestId ? { requestId: event.requestId, request: event.request } : permission)
          : [...current, { requestId: event.requestId, request: event.request }]);
        break;
      case "permission.resolved":
        setPermissions((current) => current.map((permission) => permission.requestId === event.requestId ? { ...permission, response: event.response } : permission));
        break;
      case "elicitation.requested": {
        const requestSessionId = "sessionId" in event.request ? String(event.request.sessionId) : undefined;
        if (requestSessionId === currentSessionId) addTimelineItem("elicitation", requestIdKey(event.requestId));
        setElicitations((current) => current.some((elicitation) => elicitation.requestId === event.requestId)
          ? current.map((elicitation) => elicitation.requestId === event.requestId ? { requestId: event.requestId, request: event.request } : elicitation)
          : [...current, { requestId: event.requestId, request: event.request }]);
        break;
      }
      case "elicitation.resolved":
        setElicitations((current) => current.map((elicitation) => elicitation.requestId === event.requestId ? { ...elicitation, response: event.response } : elicitation));
        break;
      case "toast": showToast(event.message); break;
    }
  };

  const initializeBackend = async (operationGeneration: number) => {
    const initialized = await client.initialize({
      protocolVersion: 2,
      info: { name: "rla-webui", title: "Really Light Agent Web UI", version: "0.1.0" },
      capabilities: { elicitation: { form: {} } },
    });
    if (operationGeneration !== sessionOperationGeneration) return;
    setInitialization(initialized);
    const [availableAgents, listed] = await Promise.all([client.listAgents(), client.listSessions()]);
    if (operationGeneration !== sessionOperationGeneration) return;
    setAgents(availableAgents.agents);
    setSessions(listed.sessions);
    const first = listed.sessions[0];
    if (!first) {
      setSessionReady(false);
      return;
    }
    currentSessionId = first.sessionId;
    setActiveSessionId(first.sessionId);
    const resumed = await client.resumeSession({
      sessionId: first.sessionId,
      agentId: first.agentId,
      cwd: first.cwd,
      additionalDirectories: first.additionalDirectories,
      replayFrom: { type: "recent", limit: recentReplayLimit },
    });
    if (operationGeneration !== sessionOperationGeneration || currentSessionId !== first.sessionId) return;
    finishMessageStreaming();
    setConfigOptions(resumed.configOptions ?? []);
    setSessionReady(true);
    conversationScroller?.scrollToLatest("auto");
  };

  const changeEndpoint = (raw: string) => {
    if (typeof client.setEndpoint !== "function") {
      showToast("This client does not support changing the daemon URL");
      return;
    }
    const url = raw.trim();
    if (!url) return;
    const operationGeneration = ++sessionOperationGeneration;
    currentSessionId = "";
    setActiveSessionId("");
    setSessionReady(false);
    setSessions([]);
    setInitialization(undefined);
    setAgents([]);
    resetSessionView();
    setConnection("connecting");
    void (async () => {
      await client.setEndpoint?.(url);
      if (operationGeneration !== sessionOperationGeneration) return;
      const active = typeof client.endpoint === "function" ? String(client.endpoint()) : url;
      setEndpoint(active);
      await initializeBackend(operationGeneration);
    })().catch((error: unknown) => {
      if (operationGeneration !== sessionOperationGeneration) return;
      setConnection("disconnected");
      showToast(error instanceof Error ? error.message : "Unable to change the ACP daemon");
    });
  };

  onSettled(() => {
    const syncComposerClearance = () => {
      window.cancelAnimationFrame(composerResizeFrame ?? 0);
      const clearance = Math.ceil(composerElement.getBoundingClientRect().height + 20);
      composerElement.parentElement?.style.setProperty("--composer-clearance", `${clearance}px`);
      composerResizeFrame = window.requestAnimationFrame(() => {
        conversationScroller?.syncLayout();
        composerResizeFrame = undefined;
      });
    };
    const composerObserver = new ResizeObserver(syncComposerClearance);
    composerObserver.observe(composerElement);
    syncComposerClearance();

    const unsubscribe = client.subscribe(handleEvent);
    void initializeBackend(++sessionOperationGeneration).catch((error: unknown) => {
      setConnection("disconnected");
      showToast(error instanceof Error ? error.message : "Unable to initialize ACP backend");
    });
    return () => {
      unsubscribe();
      composerObserver.disconnect();
      window.cancelAnimationFrame(composerResizeFrame ?? 0);
      window.clearTimeout(toastTimer);
    };
  });

  const filteredSessions = () => {
    const query = sessionSearch().trim().toLocaleLowerCase();
    const visible = query
      ? sessions().filter((session) => `${session.title ?? ""} ${session.cwd} ${session.agentName}`.toLocaleLowerCase().includes(query))
      : sessions();
    return [...visible].sort((a, b) => {
      const timeA = Date.parse(a.updatedAt ?? "") || 0;
      const timeB = Date.parse(b.updatedAt ?? "") || 0;
      return timeB - timeA || a.sessionId.localeCompare(b.sessionId);
    });
  };

  const activeSession = () => sessions().find((session) => session.sessionId === activeSessionId());
  const modeLabel = () => configSummary(configOptions());

  const loadOlderMessages = () => {
    if (!historyReady || historyLoading || historyExhausted) return;
    if (typeof client.historyBefore !== "function") return;
    const sessionId = currentSessionId;
    if (!sessionId) return;
    if (oldestLoadedSeq <= 1) {
      historyExhausted = true;
      return;
    }
    historyLoading = true;
    void client.historyBefore(sessionId, oldestLoadedSeq, historyPageLimit).then((page) => {
      if (sessionId !== currentSessionId) return;
      if (!page || !Array.isArray(page.updates) || page.updates.length === 0 || !page.oldest) {
        historyExhausted = true;
        return;
      }
      const items: ConversationItem[] = [];
      prependTimeline = items;
      prependTimelineKeys = new Set<string>();
      try {
        for (const update of page.updates) applySessionUpdate(sessionId, update);
      } finally {
        prependTimeline = null;
        prependTimelineKeys = null;
      }
      if (page.oldest > 0 && (oldestLoadedSeq === 0 || page.oldest < oldestLoadedSeq)) oldestLoadedSeq = page.oldest;
      if (items.length > 0) {
        for (const item of items) timelineKeys.add(`${item.kind}:${item.id}`);
        setTimeline((current) => [...items, ...current]);
      }
      if (page.oldest <= 1) historyExhausted = true;
    }).catch((error: unknown) => {
      if (sessionId !== currentSessionId) return;
      showToast(error instanceof Error ? error.message : "Unable to load earlier history");
    }).finally(() => {
      if (sessionId === currentSessionId) historyLoading = false;
    });
  };

  const selectSession = (session: SessionInfo) => {
    const operationGeneration = ++sessionOperationGeneration;
    setSidebarOpen(false);
    currentSessionId = session.sessionId;
    setActiveSessionId(session.sessionId);
    resetSessionView();
    setSessionReady(false);
    for (const pending of permissions().filter((candidate) => candidate.request.sessionId === session.sessionId)) {
      addTimelineItem("permission", requestIdKey(pending.requestId));
    }
    for (const pending of elicitations().filter((candidate) => "sessionId" in candidate.request && candidate.request.sessionId === session.sessionId)) {
      addTimelineItem("elicitation", requestIdKey(pending.requestId));
    }
    void client.resumeSession({
      sessionId: session.sessionId,
      agentId: session.agentId,
      cwd: session.cwd,
      additionalDirectories: session.additionalDirectories,
      replayFrom: { type: "recent", limit: recentReplayLimit },
    }).then((response) => {
      if (operationGeneration !== sessionOperationGeneration || currentSessionId !== session.sessionId) return;
      finishMessageStreaming();
      setConfigOptions(response.configOptions ?? []);
      setSessionReady(true);
      conversationScroller?.scrollToLatest("auto");
    });
  };

  const createSession = (cwd: string, agentId: AgentId) => {
    const operationGeneration = ++sessionOperationGeneration;
    setSheet(null);
    setSidebarOpen(false);
    setSessionReady(false);
    void client.createSession({ cwd, agentId }).then((response) => {
      if (operationGeneration !== sessionOperationGeneration) return;
      currentSessionId = response.sessionId;
      setActiveSessionId(response.sessionId);
      resetSessionView();
      setSessions((current) => current.some((session) => session.sessionId === response.sessionId) ? current : [{
        sessionId: response.sessionId,
        cwd,
        agentId,
        agentName: agents().find((agent) => agent.id === agentId)?.name ?? agentId,
        title: "Untitled session",
        updatedAt: new Date().toISOString(),
      }, ...current]);
      setConfigOptions(response.configOptions ?? []);
      setSessionReady(true);
    }).catch((error: unknown) => showToast(error instanceof Error ? error.message : "Unable to create session"));
  };

  const submitPrompt = async () => {
    const draft = prompt().trim();
    const files = attachments();
    const originalSessionId = activeSessionId();
    if ((!draft && !files.length) || !sessionReady()) return;
    let text: string;
    let images: ContentBlock[];
    try {
      const imageFiles = files.filter((file) => ["image/png", "image/jpeg", "image/gif", "image/webp"].includes(file.type));
      images = await Promise.all(imageFiles.map(async (file) => {
        const bytes = new Uint8Array(await file.arrayBuffer());
        let binary = "";
        for (let i = 0; i < bytes.length; i += 32768) binary += String.fromCharCode(...bytes.subarray(i, i + 32768));
        return { type: "image" as const, mimeType: file.type, data: btoa(binary), name: file.name };
      }));
      const contents = await Promise.all(files.filter((file) => !imageFiles.includes(file)).map(async (file) => {
        const bytes = new Uint8Array(await file.arrayBuffer());
        if (bytes.includes(0)) throw new Error(`${file.name} is not a text file`);
        const content = new TextDecoder("utf-8", { fatal: true }).decode(bytes);
        return `Attached file: ${JSON.stringify(file.name)}\n\`\`\`\n${content}\n\`\`\``;
      }));
      text = [draft, ...contents].filter(Boolean).join("\n\n") || "Please describe the attached image.";
    } catch (error) {
      showToast(error instanceof Error ? error.message : "Unable to read attachment");
      return;
    }
    const sessionId = activeSessionId();
    if (!text || !sessionReady() || !sessionId || sessionId !== originalSessionId || prompt().trim() !== draft || attachments() !== files) {
      showToast("草稿或 session 已變更，請重新傳送");
      return;
    }
    // Optimistic UI: show the user bubble + working state immediately instead
    // of waiting for the backend echo (rla may echo after the turn boundary).
    // Build the timestamp-based local ID before clearing the composer.
    const optimisticId = createClientId();
    userEchoes.add(text);
    upsertMessage("user", { messageId: optimisticId, content: [{ type: "text", text }, ...images] }, false);
    setAgentState("running");
    setPrompt("");
    setAttachments([]);
    void client.sendPrompt({ sessionId, prompt: [{ type: "text", text }, ...images] }).catch((error: unknown) => {
      // Roll back the optimistic state so the composer is usable again.
      userEchoes.remove(text);
      setAgentState("idle");
      finishMessageStreaming();
      showToast(error instanceof Error ? error.message : "Unable to send message");
    });
  };

  const resolvePermission = (requestId: PendingPermission["requestId"], optionId: string) => {
    void client.resolvePermission(requestId, { outcome: { outcome: "selected", optionId } });
  };

  const respondElicitation = (requestId: PendingElicitation["requestId"], response: CreateElicitationResponse) => {
    void client.submitElicitation(requestId, response);
  };

  const cancelActiveWork = () => {
    setToolCalls((current) => current.map((toolCall) => toolCall.status === "pending" || toolCall.status === "in_progress"
      ? { ...toolCall, status: "cancelled" }
      : toolCall));
    void client.cancel(activeSessionId());
  };

  const closeActiveSession = () => {
    const session = activeSession();
    if (!session) return;
    sessionOperationGeneration += 1;
    setSheet(null);
    setSessionReady(false);
    setAgentState("idle");
    void client.closeSession({ sessionId: session.sessionId, agentId: session.agentId });
  };

  const deleteActiveSession = () => {
    const session = activeSession();
    if (!session || !window.confirm(`Delete “${session.title ?? "Untitled session"}”? This cannot be undone.`)) return;
    sessionOperationGeneration += 1;
    setSheet(null);
    setSessionReady(false);
    resetSessionView();
    void client.deleteSession({ sessionId: session.sessionId, agentId: session.agentId }).then((response) => {
      setSessions(response.sessions);
      const next = response.sessions[0];
      if (next) selectSession(next);
      else {
        currentSessionId = "";
        setActiveSessionId("");
      }
    }).catch((error: unknown) => showToast(error instanceof Error ? error.message : "Unable to delete session"));
  };

  const updateConfig = (configId: string, type: "id" | "boolean", value: string | boolean) => {
    const sessionId = activeSessionId();
    const request = type === "id" && typeof value === "string"
      ? client.setConfigOption({ sessionId, configId, type, value })
      : type === "boolean" && typeof value === "boolean"
        ? client.setConfigOption({ sessionId, configId, type, value })
        : undefined;
    void request?.then((response) => setConfigOptions(response.configOptions));
  };

  return (
    <div class={{ app: true, "sidebar-open": sidebarOpen() }}>
      <Sidebar
        open={sidebarOpen()}
        sessions={filteredSessions()}
        activeSessionId={activeSessionId()}
        search={sessionSearch()}
        connection={connection()}
        adapterSummary={agents().length
          ? `${agents().map((agent) => `${agent.name} · ACP v2`).join(" · ")} · ${endpoint()}`
          : endpoint()}
        onOpen={() => setSidebarOpen(true)}
        onClose={() => setSidebarOpen(false)}
        onSearch={setSessionSearch}
        onCreate={() => { setSidebarOpen(false); setSheet("create"); }}
        onSelect={selectSession}
        onOpenConnection={() => { setSidebarOpen(false); setSheet("connection"); }}
      />
      <main class="main-surface">
        <Topbar
          agentState={agentState()}
          agentName={activeSession()?.agentName ?? "Agent"}
          sessionTitle={activeSession()?.title ?? "Untitled session"}
          workspace={workspaceName(activeSession()?.cwd)}
          usage={usage()}
          onOpenSessions={() => setSidebarOpen(true)}
          onOpenUsage={() => setSheet("usage")}
          onOpenSettings={() => setSheet("session")}
        />
        <Conversation
          timeline={timeline()}
          agentState={agentState()}
          messages={messages()}
          errors={errors()}
          plans={plans()}
          toolCalls={toolCalls()}
          terminals={terminals()}
          permissions={permissions()}
          elicitations={elicitations()}
          onScrollerReady={(scroller) => { conversationScroller = scroller; }}
          onScrollStateChange={setShowScrollToBottom}
          onLoadOlder={loadOlderMessages}
          onResolvePermission={resolvePermission}
          onRespondElicitation={respondElicitation}
        />
        <button
          class={{ "scroll-to-bottom": true, visible: showScrollToBottom() }}
          type="button"
          aria-label="Go to latest message"
          aria-hidden={showScrollToBottom() ? "false" : "true"}
          tabindex={showScrollToBottom() ? 0 : -1}
          onClick={() => conversationScroller?.scrollToLatest("smooth")}
        >
          <DownIcon />
        </button>
        <Composer
          value={prompt()}
          agentState={agentState()}
          sessionReady={sessionReady()}
          modeLabel={modeLabel()}
          onInput={setPrompt}
          onSubmit={submitPrompt}
          onCancel={cancelActiveWork}
          attachments={attachments()}
          onAttach={(files) => {
            const combined = [...attachments(), ...files];
            const images = combined.filter((file) => ["image/png", "image/jpeg", "image/gif", "image/webp"].includes(file.type));
            const textFiles = combined.filter((file) => !images.includes(file));
            if (combined.some((file) => file.type.startsWith("image/") && !images.includes(file))) {
              showToast("圖片僅支援 PNG、JPEG、GIF、WebP");
              return;
            }
            if (combined.length > 10 || textFiles.some((file) => file.size > 256 * 1024) || textFiles.reduce((sum, file) => sum + file.size, 0) > 512 * 1024 || images.reduce((sum, file) => sum + file.size, 0) > 4 * 1024 * 1024) {
              showToast("最多 10 個附件；圖片總計上限 4 MB，文字檔單檔 256 KB、總計 512 KB");
              return;
            }
            setAttachments(combined);
          }}
          onRemoveAttachment={(index) => setAttachments(attachments().filter((_, i) => i !== index))}
          onOpenConfig={() => setSheet("config")}
          onComposerRef={(element) => { composerElement = element; }}
        />
        <div class="sidebar-edge-light" aria-hidden="true" />
        <button class="main-scrim" type="button" aria-label="Close sessions" onClick={() => setSidebarOpen(false)} />
      </main>
      <AppSheet
        kind={sheet()}
        initialization={initialization()}
        connection={connection()}
        agents={agents()}
        configOptions={configOptions()}
        usage={usage()}
        defaultCwd={activeSession()?.cwd ?? ""}
        defaultAgentId={activeSession()?.agentId ?? agents()[0]?.id ?? "rla"}
        clientSupportsFormElicitation
        endpoint={endpoint()}
        onConnectEndpoint={typeof client.setEndpoint === "function" ? changeEndpoint : undefined}
        onClose={() => setSheet(null)}
        onConfigChange={updateConfig}
        onCreateSession={createSession}
        onDeleteSession={deleteActiveSession}
        onCloseSession={closeActiveSession}
      />
      <div class={{ toast: true, show: toastVisible() }} role="status">{toast()}</div>
    </div>
  );
};
