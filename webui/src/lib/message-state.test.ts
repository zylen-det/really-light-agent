import { describe, expect, test } from "bun:test";
import type { ChatMessage, ConversationItem, TrackedToolCall } from "../types/acp";
import {
  finishMessagesById,
  resetMessageById,
  uiMessageKey,
  upsertChatMessage,
  upsertTrackedToolCall,
} from "./message-state";

describe("message-state unified identity and reset", () => {
  test("keys assistant and thought separately per daemon messageId across steps", () => {
    let messages: ChatMessage[] = [];
    let toolCalls: TrackedToolCall[] = [];

    // Step s0: thought chunks -> canonical agent_thought -> assistant text -> tool
    messages = upsertChatMessage(
      messages,
      "thought",
      { messageId: "t1:s0", content: { type: "text", text: "think " } },
      true,
      true,
      true,
    ).messages;
    messages = upsertChatMessage(
      messages,
      "thought",
      { messageId: "t1:s0", content: [{ type: "text", text: "think complete" }] },
      false,
      false,
      true,
    ).messages;
    messages = upsertChatMessage(
      messages,
      "assistant",
      { messageId: "t1:s0", content: { type: "text", text: "checking tool" } },
      true,
      true,
      true,
    ).messages;
    toolCalls = upsertTrackedToolCall(toolCalls, {
      toolCallId: "call-1",
      messageId: "t1:s0",
      title: "read",
      status: "completed",
    });

    // Step s1: separate daemon messageId
    messages = upsertChatMessage(
      messages,
      "assistant",
      { messageId: "t1:s1", content: { type: "text", text: "final answer" } },
      true,
      true,
      true,
    ).messages;

    expect(messages.map((m) => [m.id, m.messageId, m.role])).toEqual([
      ["t1:s0:thought", "t1:s0", "thought"],
      ["t1:s0:assistant", "t1:s0", "assistant"],
      ["t1:s1:assistant", "t1:s1", "assistant"],
    ]);
    expect(messages[0]!.content).toEqual([{ type: "text", text: "think complete" }]);
    expect(toolCalls[0]!.messageId).toBe("t1:s0");
  });

  test("message_reset removes all messages, tools, and timeline items for that messageId only", () => {
    const timelineKeys = new Set<string>();
    let messages: ChatMessage[] = [];
    let toolCalls: TrackedToolCall[] = [];
    let timeline: ConversationItem[] = [];

    const addMsg = (role: ChatMessage["role"], messageId: string, text: string, streaming: boolean) => {
      const res = upsertChatMessage(
        messages,
        role,
        { messageId, content: { type: "text", text } },
        true,
        streaming,
        true,
      );
      messages = res.messages;
      if (!timelineKeys.has(`message:${res.id}`)) {
        timelineKeys.add(`message:${res.id}`);
        timeline = [...timeline, { kind: "message", id: res.id }];
      }
    };

    // Committed step s0
    addMsg("assistant", "t1:s0", "step 0", false);
    toolCalls = upsertTrackedToolCall(toolCalls, {
      toolCallId: "call-s0",
      messageId: "t1:s0",
      status: "completed",
    });
    timelineKeys.add("tool:call-s0");
    timeline = [...timeline, { kind: "tool", id: "call-s0" }];

    // Failed attempt on step s1 (mix of settled/non-streaming thought + streaming text + tool call)
    addMsg("thought", "t1:s1", "bad thought", false);
    addMsg("assistant", "t1:s1", "bad partial", false);
    toolCalls = upsertTrackedToolCall(toolCalls, {
      toolCallId: "call-s1-fail",
      messageId: "t1:s1",
      status: "in_progress",
    });
    timelineKeys.add("tool:call-s1-fail");
    timeline = [...timeline, { kind: "tool", id: "call-s1-fail" }];

    // Apply message_reset for t1:s1
    const reset = resetMessageById({ messages, toolCalls, timeline, timelineKeys }, "t1:s1");
    messages = reset.messages;
    toolCalls = reset.toolCalls;
    timeline = reset.timeline;

    expect(messages.map((m) => m.messageId)).toEqual(["t1:s0"]);
    expect(toolCalls.map((tc) => tc.toolCallId)).toEqual(["call-s0"]);
    expect(timeline).toEqual([
      { kind: "message", id: uiMessageKey("assistant", "t1:s0") },
      { kind: "tool", id: "call-s0" },
    ]);
    expect(timelineKeys.has(`message:${uiMessageKey("assistant", "t1:s1")}`)).toBe(false);
    expect(timelineKeys.has("tool:call-s1-fail")).toBe(false);

    // Retry succeeds on same messageId t1:s1 (even reusing same toolCallId)
    addMsg("assistant", "t1:s1", "good retry", true);
    messages = finishMessagesById(messages, "t1:s1");
    expect(messages.map((m) => [m.messageId, m.streaming, (m.content[0] as { text: string }).text])).toEqual([
      ["t1:s0", false, "step 0"],
      ["t1:s1", false, "good retry"],
    ]);
  });
});
