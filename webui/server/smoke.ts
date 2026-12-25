import { mkdtemp, readFile, rm } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";

export {};

const repoRoot = resolve(import.meta.dir, "..", "..");
const timeout = (milliseconds: number) => new Promise<never>((_, reject) => {
  setTimeout(() => reject(new Error(`Timed out after ${milliseconds}ms`)), milliseconds);
});

async function startIsolatedDaemon() {
  const workDir = await mkdtemp(join(tmpdir(), "rla-webui-smoke-"));
  const stateDir = join(workDir, "state");
  const binPath = join(workDir, "rla");
  const urlFile = join(workDir, "daemon.url");

  const build = Bun.spawn(["go", "build", "-o", binPath, "./cmd/rla"], {
    cwd: repoRoot,
    stdout: "inherit",
    stderr: "inherit",
  });
  const buildCode = await build.exited;
  if (buildCode !== 0) throw new Error(`go build ./cmd/rla failed with code ${buildCode}`);

  const daemon = Bun.spawn([binPath, "--serve", "127.0.0.1:0", "--state", stateDir, "--url-file", urlFile], {
    cwd: repoRoot,
    stdout: "ignore",
    stderr: "inherit",
  });

  const deadline = Date.now() + 10_000;
  let daemonURL = "";
  while (Date.now() < deadline) {
    try {
      const content = (await readFile(urlFile, "utf8")).trim();
      if (content.startsWith("ws://") || content.startsWith("wss://")) {
        daemonURL = content;
        break;
      }
    } catch {
      // waiting for daemon to write url-file
    }
    await Bun.sleep(50);
  }
  if (!daemonURL) {
    daemon.kill();
    await rm(workDir, { recursive: true, force: true });
    throw new Error("Timed out waiting for isolated rla daemon to start");
  }

  return {
    daemonURL,
    workDir,
    async stop() {
      daemon.kill("SIGTERM");
      await Promise.race([daemon.exited, Bun.sleep(2000)]);
      await rm(workDir, { recursive: true, force: true });
    },
  };
}

async function request(socket: WebSocket, id: number, method: string, params: unknown) {
  socket.send(JSON.stringify({ jsonrpc: "2.0", id, method, params }));
  return Promise.race([
    new Promise<unknown>((resolveReq, reject) => {
      const onMessage = (event: MessageEvent) => {
        const message = JSON.parse(String(event.data));
        if (message.id !== id) return;
        socket.removeEventListener("message", onMessage);
        if (message.error) reject(new Error(message.error.message ?? "rla request failed"));
        else resolveReq(message.result);
      };
      socket.addEventListener("message", onMessage);
    }),
    timeout(15_000),
  ]);
}

const daemon = await startIsolatedDaemon();
const socket = new WebSocket(daemon.daemonURL);
try {
  await Promise.race([
    new Promise<void>((resolveOpen, reject) => {
      socket.addEventListener("open", () => resolveOpen(), { once: true });
      socket.addEventListener("error", () => reject(new Error(`Unable to connect to rla daemon at ${daemon.daemonURL}`)), { once: true });
    }),
    timeout(5_000),
  ]);
  const initialized = await request(socket, 1, "rla/initialize", {
    protocolVersion: 1,
    clientInfo: { name: "smoke-test", version: "0.1.0" },
  }) as { info?: { name?: string }; protocolVersion?: number };
  if (initialized.info?.name !== "really-light-agent" || initialized.protocolVersion !== 1) {
    throw new Error(`Unexpected rla/initialize response: ${JSON.stringify(initialized)}`);
  }

  // Verify nonexistent cwd is rejected
  let rejectedMissingCwd = false;
  try {
    await request(socket, 2, "rla/session/new", { cwd: join(daemon.workDir, "does-not-exist") });
  } catch {
    rejectedMissingCwd = true;
  }
  if (!rejectedMissingCwd) throw new Error("Expected rla/session/new to reject nonexistent cwd");

  const smokeCwd = await mkdtemp(join(tmpdir(), "rla-webui-cwd-"));
  try {
    const created = await request(socket, 3, "rla/session/new", { cwd: smokeCwd }) as { id?: unknown };
    if (typeof created.id !== "string") throw new Error("rla/session/new did not return id");
    const listed = await request(socket, 4, "rla/session/list", {}) as { sessions?: Array<{ sessionId?: unknown; cwd?: unknown }> };
    if (!Array.isArray(listed.sessions) || listed.sessions.length < 1) throw new Error("rla/session/list did not return created session");
    await request(socket, 5, "rla/session/subscribe", {
      sessionId: created.id,
      limit: 80,
    });
    const forked = await request(socket, 6, "rla/session/fork", { sessionId: created.id }) as { id?: unknown };
    if (typeof forked.id !== "string") throw new Error("rla/session/fork did not return id");
    await request(socket, 7, "rla/session/delete", { sessionId: forked.id });
    await request(socket, 8, "rla/session/delete", { sessionId: created.id });
  } finally {
    await rm(smokeCwd, { recursive: true, force: true });
  }
  console.log(`Isolated rla smoke test passed on ${daemon.daemonURL}`);
} finally {
  socket.close();
  await daemon.stop();
}
