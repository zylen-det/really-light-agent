import { describe, expect, test } from "bun:test";
import { UserEchoes } from "./user-echo";

describe("optimistic user echo reconciliation", () => {
  test("suppresses both RLA echo IDs without hiding a later identical turn", () => {
    const echoes = new UserEchoes();
    echoes.add("hello");
    expect(echoes.suppress("turn1", "hello")).toBe(true);
    expect(echoes.suppress("turn1:user", "hello")).toBe(true);
    expect(echoes.suppress("turn2:user", "hello")).toBe(false);
    echoes.add("hello");
    expect(echoes.suppress("turn3:user", "hello")).toBe(true);
    expect(echoes.suppress("turn3", "hello")).toBe(true);
  });
  test("clears pending state between sessions", () => {
    const echoes = new UserEchoes();
    echoes.add("hello");
    echoes.reset();
    expect(echoes.suppress("turn:user", "hello")).toBe(false);
  });
});
