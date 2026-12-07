import { describe, expect, test } from "bun:test";
import type { SessionNotification } from "@agentclientprotocol/sdk";
import { AgentEventNormalizer } from "./agent-events";

describe("Agent event normalizer", () => {
  test("normalizes OpenCode ACP updates into the browser event shape", () => {
    const normalizer = new AgentEventNormalizer();
    const event = normalizer.openCodeSessionUpdate({
      sessionId: "opencode:native",
      update: {
        sessionUpdate: "agent_message_chunk",
        content: { type: "text", text: "hello" },
      },
    } as SessionNotification);

    expect(event).toMatchObject({
      type: "session.update",
      notification: {
        sessionId: "opencode:native",
        update: { sessionUpdate: "agent_message_chunk", content: { text: "hello" } },
      },
    });
    expect(event?.notification.update.messageId).toBeString();
  });

  test("wraps Pi updates in the same browser event shape", () => {
    const normalizer = new AgentEventNormalizer();

    expect(normalizer.sessionUpdate("pi:native:key", {
      sessionUpdate: "state_update",
      state: "running",
    })).toEqual({
      type: "session.update",
      notification: {
        sessionId: "pi:native:key",
        update: { sessionUpdate: "state_update", state: "running" },
      },
    });
  });

  test("normalizes structured ACP request errors", () => {
    const normalizer = new AgentEventNormalizer();
    const error = Object.assign(new Error("provider authentication required"), {
      code: -32000,
      data: { providerId: "openai" },
    });

    expect(normalizer.error(error, {
      sessionId: "opencode:native",
      source: "opencode-acp",
      phase: "prompt",
    })).toMatchObject({
      type: "agent.error",
      error: {
        sessionId: "opencode:native",
        source: "opencode-acp",
        phase: "prompt",
        kind: "authentication",
        code: -32000,
        message: "provider authentication required",
        details: { providerId: "openai" },
      },
    });
  });

  test("classifies model connection failures", () => {
    const normalizer = new AgentEventNormalizer();
    const event = normalizer.error(new Error("Connection timed out while contacting model provider"), {
      sessionId: "pi:native:key",
      source: "pi-rpc",
      phase: "prompt",
    });

    expect(event.error.kind).toBe("connection");
    expect(event.error.errorId).toBeString();
    expect(event.error.timestamp).toBeString();
  });

  test("reuses generated message IDs until the session is reset", () => {
    const normalizer = new AgentEventNormalizer();
    const notification = {
      sessionId: "opencode:native",
      update: {
        sessionUpdate: "agent_message_chunk",
        content: { type: "text", text: "chunk" },
      },
    } as SessionNotification;

    const first = normalizer.openCodeSessionUpdate(notification)?.notification.update.messageId;
    const second = normalizer.openCodeSessionUpdate(notification)?.notification.update.messageId;
    normalizer.resetSession("opencode:native");
    const third = normalizer.openCodeSessionUpdate(notification)?.notification.update.messageId;

    expect(first).toBe(second);
    expect(third).not.toBe(first);
  });
});
