import { describe, expect, test } from "bun:test";
import type { InitializeResponse, SessionNotification } from "@agentclientprotocol/sdk";
import {
  toV2ConfigOptions,
  toV2InitializeResponse,
  toV2PermissionRequest,
  toV2SessionNotification,
} from "./acp-compat";

describe("ACP v1 to v2 compatibility", () => {
  test("renames config and group identifiers", () => {
    const result = toV2ConfigOptions([{
      id: "model",
      name: "Model",
      type: "select",
      currentValue: "fast",
      options: [{ group: "recommended", name: "Recommended", options: [{ value: "fast", name: "Fast" }] }],
    }]);
    expect(result).toEqual([{
      configId: "model",
      name: "Model",
      type: "select",
      currentValue: "fast",
      options: [{ groupId: "recommended", name: "Recommended", options: [{ value: "fast", name: "Fast" }] }],
    }]);
  });

  test("maps OpenCode initialize metadata to the frontend shape", () => {
    const response: InitializeResponse = {
      protocolVersion: 1,
      agentInfo: { name: "OpenCode", version: "1.18.26" },
      agentCapabilities: { loadSession: true, sessionCapabilities: { list: {}, resume: {}, close: {} } },
    };
    expect(toV2InitializeResponse(response)).toMatchObject({
      protocolVersion: 2,
      info: { name: "OpenCode", title: "OpenCode", version: "1.18.26" },
      capabilities: { session: { list: {}, resume: {}, close: {} } },
    });
  });

  test("wraps legacy permission tool calls in a v2 subject", () => {
    const result = toV2PermissionRequest({
      sessionId: "one",
      toolCall: { toolCallId: "tool", title: "Edit auth.ts", kind: "edit" },
      options: [{ optionId: "allow", name: "Allow", kind: "allow_once" }],
    });

    expect(result).toMatchObject({
      sessionId: "one",
      title: "Edit auth.ts",
      subject: { type: "tool_call", toolCall: { toolCallId: "tool", kind: "edit" } },
      options: [{ optionId: "allow" }],
    });
  });

  test("maps legacy plans and tool creation updates", () => {
    const plan = toV2SessionNotification({
      sessionId: "one",
      update: {
        sessionUpdate: "plan",
        entries: [{ content: "Inspect", priority: "high", status: "pending" }],
      },
    } as SessionNotification, () => "message");
    const tool = toV2SessionNotification({
      sessionId: "one",
      update: { sessionUpdate: "tool_call", toolCallId: "tool", title: "Read" },
    } as SessionNotification, () => "message");

    expect(plan?.update).toMatchObject({
      sessionUpdate: "plan_update",
      plan: { type: "items", planId: "opencode-plan" },
    });
    expect(tool?.update).toMatchObject({ sessionUpdate: "tool_call_update", toolCallId: "tool" });
  });
});
