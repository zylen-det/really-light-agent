import { afterEach, describe, expect, test } from "bun:test";
import { mkdtemp, mkdir, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { PiSessionIndex } from "./pi-rpc";

const roots: string[] = [];
afterEach(async () => {
  await Promise.all(roots.splice(0).map((root) => rm(root, { recursive: true, force: true })));
});

const sessionText = (id: string, cwd: string) => [
  JSON.stringify({ type: "session", version: 3, id, timestamp: "2026-01-01T00:00:00.000Z", cwd }),
  JSON.stringify({ type: "message", id: "one", parentId: null, timestamp: "2026-01-01T00:00:01.000Z", message: { role: "user", content: "First prompt" } }),
  JSON.stringify({ type: "session_info", id: "two", parentId: "one", timestamp: "2026-01-01T00:00:02.000Z", name: "Named Pi session" }),
  "",
].join("\n");

describe("Pi session index", () => {
  test("lists top-level project sessions with an opaque agent-qualified key", async () => {
    const root = await mkdtemp(join(tmpdir(), "pi-index-"));
    roots.push(root);
    const project = join(root, "--workspace--");
    await mkdir(project);
    await writeFile(join(project, "session.jsonl"), sessionText("native-id", "/workspace"));

    const listed = await new PiSessionIndex(root).listSessions();

    expect(listed.sessions).toHaveLength(1);
    expect(listed.sessions[0]).toMatchObject({
      cwd: "/workspace",
      title: "Named Pi session",
      agentId: "pi",
      agentName: "Pi",
    });
    expect(listed.sessions[0]?.sessionId).toMatch(/^pi:native-id:/);
  });

  test("deletes only a session resolved from the server-side index", async () => {
    const root = await mkdtemp(join(tmpdir(), "pi-index-"));
    roots.push(root);
    const project = join(root, "--workspace--");
    await mkdir(project);
    const path = join(project, "session.jsonl");
    await writeFile(path, sessionText("delete-id", "/workspace"));
    const index = new PiSessionIndex(root);
    const listed = await index.listSessions();

    await index.deleteSession(listed.sessions[0]!.sessionId);

    expect(await Bun.file(path).exists()).toBe(false);
    await expect(index.deleteSession("pi:unknown:key")).rejects.toThrow("Pi session not found");
  });
});
