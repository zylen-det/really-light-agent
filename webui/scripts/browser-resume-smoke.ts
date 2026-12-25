import { mkdir, rm, writeFile } from "node:fs/promises";
import { join, resolve } from "node:path";

const root = resolve(import.meta.dir, "..");
const frontendPort = 5197 + (process.pid % 100);
const cdpPort = 9397 + (process.pid % 100);
const appUrl = `http://127.0.0.1:${frontendPort}`;
const artifactsDir = join(root, "artifacts", "browser");
const profileDir = `/tmp/rla-webui-browser-${process.pid}`;

type CdpResult = { result?: { value?: unknown; description?: string }; exceptionDetails?: { text?: string } };

class CdpClient {
  #socket: WebSocket;
  #nextId = 1;
  #pending = new Map<number, { resolve(value: any): void; reject(error: Error): void }>();

  constructor(socket: WebSocket) {
    this.#socket = socket;
    socket.addEventListener("message", (event) => {
      let message: { id?: number; result?: unknown; error?: { message?: string } };
      try { message = JSON.parse(String(event.data)); } catch { return; }
      if (message.id === undefined) return;
      const pending = this.#pending.get(message.id);
      if (!pending) return;
      this.#pending.delete(message.id);
      if (message.error) pending.reject(new Error(message.error.message ?? "CDP command failed"));
      else pending.resolve(message.result);
    });
  }

  call<T = unknown>(method: string, params?: Record<string, unknown>) {
    const id = this.#nextId++;
    return new Promise<T>((resolveCall, reject) => {
      this.#pending.set(id, { resolve: resolveCall, reject });
      this.#socket.send(JSON.stringify({ id, method, params }));
    });
  }

  async evaluate<T>(expression: string): Promise<T> {
    const response = await this.call<CdpResult>("Runtime.evaluate", {
      expression,
      awaitPromise: true,
      returnByValue: true,
    });
    if (response.exceptionDetails) throw new Error(response.exceptionDetails.text ?? "Browser evaluation failed");
    return response.result?.value as T;
  }

  async screenshot(path: string) {
    const response = await this.call<{ data: string }>("Page.captureScreenshot", { format: "png" });
    await writeFile(path, Buffer.from(response.data, "base64"));
  }

  close() { this.#socket.close(); }
}

async function waitFor(label: string, check: () => Promise<boolean>, timeoutMs = 15_000) {
  const deadline = Date.now() + timeoutMs;
  let lastError = "";
  while (Date.now() < deadline) {
    try {
      if (await check()) return;
    } catch (error) {
      lastError = error instanceof Error ? error.message : String(error);
    }
    await Bun.sleep(100);
  }
  throw new Error(`Timed out waiting for ${label}${lastError ? `: ${lastError}` : ""}`);
}

async function waitForHttp(url: string) {
  await waitFor(url, async () => {
    try { return (await fetch(url)).ok; } catch { return false; }
  });
}

async function openBrowser() {
  const chromium = Bun.spawn([
    "chromium",
    "--headless=new",
    "--no-sandbox",
    "--disable-gpu",
    "--disable-dev-shm-usage",
    `--user-data-dir=${profileDir}`,
    `--remote-debugging-port=${cdpPort}`,
    "--remote-debugging-address=127.0.0.1",
    "about:blank",
  ], { stdout: "ignore", stderr: "ignore" });
  await waitForHttp(`http://127.0.0.1:${cdpPort}/json/version`);
  const target = await fetch(`http://127.0.0.1:${cdpPort}/json/new?${encodeURIComponent(appUrl)}`, { method: "PUT" }).then((response) => response.json() as Promise<{ webSocketDebuggerUrl: string }>);
  const socket = new WebSocket(target.webSocketDebuggerUrl);
  await new Promise<void>((resolveOpen, reject) => {
    socket.addEventListener("open", () => resolveOpen(), { once: true });
    socket.addEventListener("error", () => reject(new Error("Unable to connect to Chromium DevTools")), { once: true });
  });
  const cdp = new CdpClient(socket);
  await cdp.call("Page.enable");
  await cdp.call("Runtime.enable");
  await cdp.call("Emulation.setDeviceMetricsOverride", { width: 430, height: 932, deviceScaleFactor: 1, mobile: true });
  await waitFor("app shell", async () => (await cdp.evaluate<boolean>("Boolean(document.querySelector('.app'))")));
  return { cdp, chromium };
}

const sessionSnapshot = `(() => {
  const sections = [...document.querySelectorAll('.sidebar-section')];
  const section = sections.find((candidate) => candidate.querySelector('.section-label-copy')?.textContent?.trim() === 'Recent sessions');
  const buttons = section ? [...section.querySelectorAll('.session')] : [];
  return {
    count: buttons.length,
    labels: buttons.map((button) => button.textContent?.replace(/\\s+/g, ' ').trim() ?? ''),
  };
})()`;

function streamingFixture() {
  const message = (seq: number, text: string) => ({
    seq, sessionUpdate: "agent_message_chunk", messageId: String(seq),
    content: { type: "text", text },
  });
  let sendChunk: () => void;
  let releasePage: (() => void) | undefined;
  const server = Bun.serve({
    hostname: "127.0.0.1", port: 0,
    fetch(req, server) {
      if (!server.upgrade(req)) return new Response(null, { status: 400 });
    },
    websocket: {
      message(ws, raw) {
        const { method, id } = JSON.parse(String(raw));
        const reply = (result: unknown) => ws.send(JSON.stringify({ jsonrpc: "2.0", id, result }));
        const update = (update: unknown) => ws.send(JSON.stringify({
          jsonrpc: "2.0", method: "session/update", params: { sessionId: "test", update },
        }));
        switch (method) {
          case "initialize": reply({ protocolVersion: 2 }); break;
          case "session/list": reply({ sessions: [{ sessionId: "test", cwd: "/tmp" }] }); break;
          case "session/load":
            for (let i = 21; i <= 33; i++) update(message(i, "Row " + i + " content".repeat(70)));
            update({ sessionUpdate: "replay_complete" });
            reply({});
            update({ sessionUpdate: "state_update", state: "running" });
            update(message(34, "Live"));
            sendChunk = () => update(message(34, " growth".repeat(100)));
            break;
          case "_rla/session/replay-before":
            releasePage = () => reply({ oldest: 1, newest: 20, updates: [
              message(1, "History" + " earlier".repeat(100)),
              { sessionUpdate: "tool_call_update", toolCallId: "old", title: "Old tool", status: "completed" },
            ] });
            break;
        }
      },
    },
  });
  return {
    url: `ws://127.0.0.1:${server.port}`,
    close: () => server.stop(true),
    async check(cdp: CdpClient) {
      const top = "document.querySelector('.chat').scrollTop = 0";
      const position = `[...document.querySelectorAll('.md')].find(el => el.textContent.startsWith('Row 21')).getBoundingClientRect().top`;
      await waitFor("live output", () => cdp.evaluate("!!document.querySelector('.stream-cursor')"));
      await cdp.evaluate(top);
      await waitFor("local history", () => cdp.evaluate("document.body.innerText.includes('Row 21')"));
      await cdp.evaluate(top);
      await waitFor("history request", async () => !!releasePage);
      const before = await cdp.evaluate<number>(position);
      const verify = async () => {
        await cdp.evaluate("new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(() => resolve(true))))");
        const after = await cdp.evaluate<number>(position);
        if (Math.abs(after - before) > 1) throw new Error(`Row moved from ${before} to ${after}`);
        if (!await cdp.evaluate("document.querySelector('.stream-cursor')?.textContent.startsWith('Live') && document.querySelectorAll('.stream-cursor').length === 1")) throw new Error("Lost live cursor");
      };
      sendChunk();
      await waitFor("chunk during history request", () => cdp.evaluate("document.body.innerText.includes('growth')"));
      await verify();
      releasePage!();
      await waitFor("remote history", () => cdp.evaluate("document.body.innerText.includes('History earlier')"));
      await verify();
      console.log("Streaming history scroll passed");
    },
  };
}

function seededResumeFixture() {
  const now = Date.now();
  const sessions = Array.from({ length: 5 }, (_, idx) => ({
    sessionId: `seed-${idx + 1}`,
    cwd: `/tmp/workspace-${idx + 1}`,
    title: `Seeded session ${idx + 1}`,
    updatedAt: new Date(now - idx * 60_000).toISOString(),
  }));
  const configOptions = [
    {
      configId: "model",
      type: "select",
      name: "Model",
      currentValue: "codex/gpt-5.4",
      options: [
        { value: "codex/gpt-5.4", name: "codex/gpt-5.4" },
        { value: "anthropic/claude-sonnet-4.6", name: "anthropic/claude-sonnet-4.6" },
      ],
    },
    {
      configId: "reasoning",
      type: "select",
      name: "Reasoning effort",
      currentValue: "medium",
      options: [
        { value: "", name: "Default" },
        { value: "low", name: "low" },
        { value: "medium", name: "medium" },
        { value: "high", name: "high" },
      ],
    },
    {
      configId: "permission",
      type: "select",
      name: "Permission",
      currentValue: "yolo",
      options: [
        { value: "ask", name: "Ask before tools" },
        { value: "yolo", name: "Allow automatically" },
      ],
    },
  ];
  const server = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    fetch(req, srv) {
      if (!srv.upgrade(req)) return new Response(null, { status: 400 });
    },
    websocket: {
      message(ws, raw) {
        const { method, id, params } = JSON.parse(String(raw)) as { method?: string; id?: number; params?: Record<string, unknown> };
        const reply = (result: unknown) => ws.send(JSON.stringify({ jsonrpc: "2.0", id, result }));
        const update = (sessionId: string, upd: unknown) =>
          ws.send(JSON.stringify({ jsonrpc: "2.0", method: "session/update", params: { sessionId, update: upd } }));
        switch (method) {
          case "initialize":
            reply({ protocolVersion: 2, info: { name: "really-light-agent", version: "test" } });
            break;
          case "session/list":
            reply({ sessions });
            break;
          case "session/load": {
            const sid = String(params?.sessionId ?? "seed-1");
            update(sid, { seq: 1, sessionUpdate: "user_message_chunk", messageId: `${sid}:1:user`, content: { type: "text", text: `Prompt in ${sid}` } });
            update(sid, {
              seq: 2,
              sessionUpdate: "tool_call_update",
              toolCallId: `tool-${sid}`,
              kind: "read",
              title: `Read file in ${sid}`,
              status: "completed",
              rawInput: { path: `/tmp/workspace-${sid}/README.md` },
              content: [{ type: "content", content: { type: "text", text: "ok" } }],
            });
            update(sid, { seq: 3, sessionUpdate: "agent_message_chunk", messageId: `${sid}:2`, content: { type: "text", text: `Reply in ${sid}` } });
            update(sid, { sessionUpdate: "replay_complete" });
            reply({ sessionId: sid, configOptions });
            break;
          }
          case "session/set_config_option":
            reply({ configOptions });
            break;
          default:
            reply({});
        }
      },
    },
  });
  return {
    url: `ws://127.0.0.1:${server.port}`,
    close: () => server.stop(true),
  };
}

async function main() {
  await mkdir(artifactsDir, { recursive: true });
  const streaming = Bun.argv.includes("--streaming") ? streamingFixture() : undefined;
  const seeded = streaming ? undefined : seededResumeFixture();
  const env = { ...process.env, NODE_ENV: "development", VITE_ACP_WS_URL: streaming?.url ?? seeded!.url };
  const frontend = Bun.spawn(["bunx", "vite", "--host", "127.0.0.1", "--port", String(frontendPort)], { cwd: root, env, stdout: "ignore", stderr: "ignore" });
  let browser: { cdp: CdpClient; chromium: Bun.Subprocess } | undefined;
  try {
    await waitForHttp(appUrl);
    browser = await openBrowser();
    const { cdp } = browser;
    if (streaming) return await streaming.check(cdp);

    await waitFor("ACP connection", async () => (await cdp.evaluate<boolean>("document.body.innerText.includes('rla ACP')")));
    await cdp.evaluate("document.querySelector('button[aria-label=\\\"Sessions\\\"]')?.click()");
    await waitFor("at least five recent sessions", async () => {
      const snapshot = await cdp.evaluate<{ count: number }>(sessionSnapshot);
      return snapshot.count >= 5;
    });

    const snapshot = await cdp.evaluate<{ count: number; labels: string[] }>(sessionSnapshot);
    const targetLabel = snapshot.labels[4];
    if (!targetLabel) throw new Error("The fifth recent session is not present");
    await cdp.evaluate(`(() => {
      const sections = [...document.querySelectorAll('.sidebar-section')];
      const section = sections.find((candidate) => candidate.querySelector('.section-label-copy')?.textContent?.trim() === 'Recent sessions');
      const button = section?.querySelectorAll('.session')[4];
      if (!button) throw new Error('The fifth recent session button disappeared');
      button.click();
    })()`);

    await waitFor("fifth session selection", async () => (await cdp.evaluate<boolean>(`[...document.querySelectorAll('.sidebar-section')].some((section) => section.querySelector('.section-label-copy')?.textContent?.trim() === 'Recent sessions' && [...section.querySelectorAll('.session')].some((button) => button.classList.contains('active') && button.textContent?.replace(/\\s+/g, ' ').trim() === ${JSON.stringify(targetLabel)}))`)));
    await waitFor("replayed user message at the start of the fifth session", async () => (await cdp.evaluate<boolean>(`(() => {
      const chat = document.querySelector('.chat');
      if (chat) chat.scrollTo({ top: 0, behavior: 'auto' });
      return [...document.querySelectorAll('.user-bubble p')].some((node) => (node.textContent ?? '').trim().length > 0);
    })()`)));
    await waitFor("replayed assistant message at the end of the fifth session", async () => (await cdp.evaluate<boolean>(`(() => {
      const chat = document.querySelector('.chat');
      if (chat) chat.scrollTo({ top: chat.scrollHeight, behavior: 'auto' });
      return [...document.querySelectorAll('.assistant .md')].some((node) => (node.textContent ?? '').trim().length > 0);
    })()`)));

    await waitFor("completed tool calls in the fifth session", async () => (await cdp.evaluate<boolean>(`(() => {
      const rows = [...document.querySelectorAll('.disclosure')];
      if (rows.length === 0) return false;
      const titles = rows.map((row) => row.querySelector('.disc-title')?.textContent?.trim() ?? '');
      const hasPending = rows.some((row) => row.querySelector('.status-spin'));
      const hasUnknown = titles.some((title) => title === 'Tool call');
      return !hasPending && !hasUnknown;
    })()`)));

    const screenshot = join(artifactsDir, "resume-recent-5.png");
    await cdp.screenshot(screenshot);
    const configOpenFrameMs = await cdp.evaluate<number>(`new Promise((resolve) => {
      const started = performance.now();
      document.querySelector('.mode-btn')?.click();
      requestAnimationFrame(() => resolve(performance.now() - started));
    })`);
    await waitFor("configuration sheet", async () => (await cdp.evaluate<boolean>("Boolean(document.querySelector('.sheet-shell.open[aria-hidden=\"false\"]'))")));
    await Bun.sleep(450);
    const configOptionCount = await cdp.evaluate<number>("document.querySelectorAll('.sheet .option-row').length");
    if (configOptionCount > 120) throw new Error(`Configuration mounted too many options: ${configOptionCount}`);
    const modelScroller = await cdp.evaluate<{ overflowY: string; clientHeight: number; scrollHeight: number } | null>("(() => { const node = document.querySelector('.model-options-scroll'); if (!node) return null; const style = getComputedStyle(node); return { overflowY: style.overflowY, clientHeight: node.clientHeight, scrollHeight: node.scrollHeight }; })()");
    if (!modelScroller || modelScroller.overflowY !== "auto" || modelScroller.clientHeight > 220) throw new Error(`Model list is not bounded and scrollable: ${JSON.stringify(modelScroller)}`);
    const codexOptionCount = await cdp.evaluate<number>("[...document.querySelectorAll('.sheet .option-row')].filter((row) => (row.textContent ?? '').includes('codex/')).length");
    const configSelectCount = await cdp.evaluate<number>("document.querySelectorAll('.sheet select').length");
    if (configSelectCount < 2) throw new Error(`Expected reasoning and permission dropdowns, found ${configSelectCount}`);
    const configurationSections = await cdp.evaluate<string[]>("[...document.querySelectorAll('.sheet .sheet-section')].map((node) => (node.textContent ?? '').trim())");
    if (!configurationSections.includes('Permission')) throw new Error(`Permission configuration is missing: ${configurationSections.join(' | ')}`);
    if (!configurationSections.some((section) => section.toLocaleLowerCase().includes('reasoning'))) throw new Error(`Reasoning configuration is missing: ${configurationSections.join(' | ')}`);
    if (await cdp.evaluate<boolean>("Boolean(document.querySelector('.command-icon, button[aria-label=\"Commands\"], .sheet .command-row'))")) throw new Error("Slash command UI is still present");
    await cdp.evaluate("(() => { const input = document.querySelector('input[placeholder*=\"Search models\"]'); if (!input) throw new Error('Model search input is missing'); const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value').set; setter.call(input, 'codex/'); input.dispatchEvent(new Event('input', { bubbles: true })); })()");
    await waitFor("model search results", async () => (await cdp.evaluate<boolean>("[...document.querySelectorAll('.sheet .option-row')].length > 0 && [...document.querySelectorAll('.sheet .option-row')].every((row) => (row.textContent ?? '').includes('codex/'))")));
    await cdp.evaluate("(() => { const input = document.querySelector('input[placeholder*=\"Search models\"]'); if (input) { const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value').set; setter.call(input, ''); input.dispatchEvent(new Event('input', { bubbles: true })); } })()");
    const configurationScreenshot = join(artifactsDir, "configuration-open.png");
    await cdp.screenshot(configurationScreenshot);
    await cdp.evaluate("document.querySelector('.sheet')?.scrollTo({ top: document.querySelector('.sheet')?.scrollHeight ?? 0, behavior: 'auto' })");
    await Bun.sleep(100);
    const configurationSettingsScreenshot = join(artifactsDir, "configuration-settings.png");
    await cdp.screenshot(configurationSettingsScreenshot);
    console.log(JSON.stringify({
      ok: true,
      tested: "fifth recent session",
      session: targetLabel,
      messageCount: await cdp.evaluate<number>("document.querySelectorAll('.message').length"),
      toolCount: await cdp.evaluate<number>("document.querySelectorAll('.disclosure').length"),
      pendingToolCount: await cdp.evaluate<number>("document.querySelectorAll('.status-spin').length"),
      configOptionCount,
      modelScroller,
      codexOptionCount,
      configSelectCount,
      configurationSections,
      configOpenFrameMs: Math.round(configOpenFrameMs),
      screenshot,
      configurationScreenshot,
      configurationSettingsScreenshot,
    }));
  } finally {
    streaming?.close();
    seeded?.close();
    browser?.cdp.close();
    browser?.chromium.kill();
    frontend.kill();
    await Promise.allSettled([frontend.exited, browser?.chromium.exited ?? Promise.resolve(0)]);
    await rm(profileDir, { recursive: true, force: true });
  }
}

await main();
