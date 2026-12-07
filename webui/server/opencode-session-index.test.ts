import { describe, expect, test } from "bun:test";
import { toIndexedSession } from "./opencode-session-index";

describe("OpenCode global session index", () => {
  test("maps the global HTTP session shape to ACP session metadata", () => {
    expect(toIndexedSession({
      id: "ses_123",
      title: "Cross-workspace session",
      location: { directory: "/workspace/other-project" },
      time: { updated: 1_700_000_000_000 },
    })).toEqual({
      sessionId: "opencode:ses_123",
      title: "Cross-workspace session",
      cwd: "/workspace/other-project",
      updatedAt: "2023-11-14T22:13:20.000Z",
      agentId: "opencode",
      agentName: "OpenCode",
    });
  });

  test("rejects entries without a session ID or cwd", () => {
    expect(toIndexedSession({ id: "ses_123", location: {} })).toBeUndefined();
    expect(toIndexedSession({ location: { directory: "/workspace" } })).toBeUndefined();
  });
});
