/// <reference types="bun" />

import { describe, expect, test } from "bun:test";
import { createClientId } from "./client-id";

describe("createClientId", () => {
  test("creates timestamp-based IDs", () => {
    expect(createClientId()).toMatch(/^client-[a-z0-9]+$/);
  });

  test("keeps IDs unique when multiple IDs are created in the same millisecond", () => {
    const first = createClientId();
    const second = createClientId();

    expect(second).not.toBe(first);
  });
});
