import type { ChatMessage, ContentBlock, ConversationItem, TrackedToolCall } from "../types/acp";

export interface MessageUpdatePayload {
  messageId: string;
  partId?: string;
  content?: ContentBlock[] | ContentBlock | null;
}

export function uiMessageKey(
  role: ChatMessage["role"],
  daemonMessageId: string,
  partId?: string,
): string {
  if (role === "user") return daemonMessageId;
  if (role === "thought" && partId) return `${daemonMessageId}:thought:${partId}`;
  return `${daemonMessageId}:${role}`;
}

export function upsertChatMessage(
  current: readonly ChatMessage[],
  role: ChatMessage["role"],
  update: MessageUpdatePayload,
  append: boolean,
  streaming: boolean,
  settleExistingStreaming: boolean,
): { messages: ChatMessage[]; id: string } {
  const id = uiMessageKey(role, update.messageId, update.partId);
  const index = current.findIndex((message) => message.id === id);
  const existing: ChatMessage =
    index >= 0
      ? current[index]
      : { id, messageId: update.messageId, role, content: [] };

  let content: ContentBlock[];
  if (!append) {
    content =
      update.content === undefined
        ? existing.content
        : Array.isArray(update.content)
          ? update.content
          : update.content === null
            ? []
            : [update.content];
  } else {
    const chunk = update.content;
    const chunks = Array.isArray(chunk)
      ? chunk
      : chunk
        ? [chunk]
        : [];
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

  const next: ChatMessage = {
    ...existing,
    id,
    messageId: update.messageId,
    role,
    content,
    streaming,
  };

  if (index < 0) {
    const settled =
      settleExistingStreaming && current.some((message) => message.streaming)
        ? current.map((message) => (message.streaming ? { ...message, streaming: false } : message))
        : [...current];
    return { messages: [...settled, next], id };
  }

  return {
    messages: current.map((message, position) => (position === index ? next : message)),
    id,
  };
}

export function upsertTrackedToolCall(
  current: readonly TrackedToolCall[],
  patch: TrackedToolCall,
): TrackedToolCall[] {
  const existing = current.find((toolCall) => toolCall.toolCallId === patch.toolCallId) ?? {
    toolCallId: patch.toolCallId,
  };
  const next: TrackedToolCall = {
    ...existing,
    ...patch,
    messageId: patch.messageId ?? existing.messageId,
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
}

export function finishMessagesById(
  current: readonly ChatMessage[],
  messageId: string,
): ChatMessage[] {
  if (!messageId) return [...current];
  let changed = false;
  const next = current.map((message) => {
    if (message.messageId === messageId && message.streaming) {
      changed = true;
      return { ...message, streaming: false };
    }
    return message;
  });
  return changed ? next : [...current];
}

export interface ResettableConversationState {
  messages: ChatMessage[];
  toolCalls: TrackedToolCall[];
  timeline: ConversationItem[];
  timelineKeys?: Set<string>;
}

export function isUiMessageForDaemonId(uiId: string, daemonMessageId: string): boolean {
  if (!daemonMessageId) return false;
  return (
    uiId === `${daemonMessageId}:assistant` ||
    uiId === `${daemonMessageId}:thought` ||
    uiId.startsWith(`${daemonMessageId}:thought:`)
  );
}

export function clearTimelineKeysForMessage(
  timelineKeys: Set<string>,
  toolMessageIds: Map<string, string>,
  daemonMessageId: string,
): Set<string> {
  for (const key of Array.from(timelineKeys)) {
    if (key.startsWith("message:") && isUiMessageForDaemonId(key.slice(8), daemonMessageId)) {
      timelineKeys.delete(key);
    }
  }
  const removedTools = new Set<string>();
  for (const [toolId, msgId] of toolMessageIds.entries()) {
    if (msgId === daemonMessageId) {
      removedTools.add(toolId);
      toolMessageIds.delete(toolId);
      timelineKeys.delete(`tool:${toolId}`);
    }
  }
  return removedTools;
}

export function resetMessageById(
  state: ResettableConversationState,
  messageId: string,
): ResettableConversationState {
  if (!messageId) return state;
  const removedMsgIds = new Set<string>();
  const removedToolIds = new Set<string>();
  const messages = state.messages.filter((message) => {
    if (message.messageId === messageId || isUiMessageForDaemonId(message.id, messageId)) {
      removedMsgIds.add(message.id);
      return false;
    }
    return true;
  });
  const toolCalls = state.toolCalls.filter((toolCall) => {
    if (toolCall.messageId === messageId) {
      removedToolIds.add(toolCall.toolCallId);
      return false;
    }
    return true;
  });
  const timeline = state.timeline.filter((item) => {
    if (item.kind === "message" && removedMsgIds.has(item.id)) return false;
    if (item.kind === "tool" && removedToolIds.has(item.id)) return false;
    return true;
  });
  if (state.timelineKeys) {
    for (const id of removedMsgIds) state.timelineKeys.delete(`message:${id}`);
    for (const id of removedToolIds) state.timelineKeys.delete(`tool:${id}`);
  }
  return { messages, toolCalls, timeline, timelineKeys: state.timelineKeys };
}
