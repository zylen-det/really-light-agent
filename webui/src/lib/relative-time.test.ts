import { describe, expect, test } from "bun:test";
import { relativeTime } from "./relative-time";

describe("relativeTime", () => {
  const now = new Date("2026-12-07T21:00:00+08:00");

  test("uses TUI labels for recent activity", () => {
    expect(relativeTime(new Date(now.getTime() - 20_000), now)).toBe("Just now");
    expect(relativeTime(new Date(now.getTime() - 2 * 60_000), now)).toBe("2 minutes ago");
    expect(relativeTime(new Date(now.getTime() - 60 * 60_000), now)).toBe("1 hour ago");
  });

  test("formats yesterday and older timestamps", () => {
    const yesterday = new Date(now);
    yesterday.setDate(yesterday.getDate() - 1);
    yesterday.setHours(19, 4, 0, 0);
    expect(relativeTime(yesterday, now)).toBe("Yesterday 19:04");

    const older = new Date(now);
    older.setDate(older.getDate() - 2);
    older.setHours(14, 30, 0, 0);
    expect(relativeTime(older, now)).toBe(`${older.getFullYear()}-${String(older.getMonth() + 1).padStart(2, "0")}-${String(older.getDate()).padStart(2, "0")} 14:30`);
  });

  test("handles missing and invalid values", () => {
    expect(relativeTime(undefined, now)).toBe("Unknown time");
    expect(relativeTime("not-a-time", now)).toBe("Unknown time");
  });
});
