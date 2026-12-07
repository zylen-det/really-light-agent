import { describe, expect, test } from "bun:test";
import { MessageSegments } from "./message-segments";

describe("message timeline segments", () => {
  test("keeps chunks together but separates text around tool calls", () => {
    const segments = new MessageSegments();
    const before = segments.message("assistant", "turn");
    expect(segments.message("assistant", "turn")).toBe(before);
    expect(segments.message("thought", "turn")).not.toBe(before);
    segments.tool("call-1");
    const after = segments.message("assistant", "turn");
    expect(after).not.toBe(before);
    segments.tool("call-1"); // completion must not split the response
    expect(segments.message("assistant", "turn")).toBe(after);
    segments.tool("call-2");
    expect(segments.message("assistant", "turn")).not.toBe(after);
    expect(segments.message("user", "turn:user")).toBe("turn:user");
  });
  test("reset clears tool identities for replay", () => {
    const segments = new MessageSegments();
    segments.tool("call");
    segments.reset();
    const before = segments.message("assistant", "turn");
    segments.tool("call");
    expect(segments.message("assistant", "turn")).not.toBe(before);
  });
});
