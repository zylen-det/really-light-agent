import { lstat, readdir, realpath, stat, unlink } from "node:fs/promises";
import { homedir } from "node:os";
import { join, relative, resolve, sep } from "node:path";

export const PI_AGENT = {
  id: "pi" as const,
  name: "Pi",
  description: "Pi coding agent over JSONL RPC",
};

export type PiIndexedSession = {
  sessionId: string;
  cwd: string;
  title?: string;
  updatedAt?: string;
  agentId: "pi";
  agentName: "Pi";
};

type SessionRecord = PiIndexedSession & { nativeId: string; path: string };
type RpcRecord = Record<string, unknown>;
type PendingRequest = {
  resolve(value: RpcRecord): void;
  reject(error: Error): void;
  timer: ReturnType<typeof setTimeout>;
};

export type PiAdapterError = {
  phase: "prompt" | "extension" | "process";
  message: string;
  kind?: "provider" | "connection" | "internal";
  retryable?: boolean;
  details?: unknown;
};

export type PiAdapterCallbacks = {
  update(sessionId: string, update: Record<string, unknown>): void;
  toast(message: string): void;
  error(error: PiAdapterError): void;
};

const keyFor = (nativeId: string, path: string) => `pi:${nativeId}:${Bun.hash(path).toString(36)}`;
const textContent = (content: unknown): string => {
  if (typeof content === "string") return content;
  if (!Array.isArray(content)) return "";
  return content.flatMap((part) => {
    if (part && typeof part === "object" && (part as RpcRecord).type === "text" && typeof (part as RpcRecord).text === "string") {
      return [(part as RpcRecord).text as string];
    }
    return [];
  }).join("");
};

const contentBlocks = (content: unknown): Array<Record<string, unknown>> => {
  if (typeof content === "string") return [{ type: "text", text: content }];
  if (!Array.isArray(content)) return [];
  return content.flatMap<RpcRecord>((part) => {
    if (!part || typeof part !== "object") return [];
    const block = part as RpcRecord;
    if (block.type === "text" && typeof block.text === "string") return [{ type: "text", text: block.text }];
    if (block.type === "image" && typeof block.data === "string" && typeof block.mimeType === "string") {
      return [{ type: "image", data: block.data, mimeType: block.mimeType }];
    }
    return [];
  });
};

const safeRecord = (value: unknown): RpcRecord => value !== null && typeof value === "object" && !Array.isArray(value)
  ? value as RpcRecord
  : {};

export class PiSessionIndex {
  readonly #root: string;
  readonly #records = new Map<string, SessionRecord>();

  constructor(sessionRoot?: string) {
    const configured = process.env.PI_CODING_AGENT_SESSION_DIR;
    this.#root = resolve(sessionRoot ?? configured ?? join(process.env.PI_CODING_AGENT_DIR ?? join(homedir(), ".pi", "agent"), "sessions"));
  }

  async listSessions(): Promise<{ sessions: PiIndexedSession[] }> {
    const paths = await this.#sessionPaths();
    const records: SessionRecord[] = [];
    for (let index = 0; index < paths.length; index += 16) {
      const batch = await Promise.all(paths.slice(index, index + 16).map((path) => this.#readSession(path)));
      records.push(...batch.filter((record): record is SessionRecord => record !== undefined));
    }
    records.sort((left, right) => Date.parse(right.updatedAt ?? "") - Date.parse(left.updatedAt ?? ""));
    this.#records.clear();
    for (const record of records) this.#records.set(record.sessionId, record);
    return { sessions: records.map(({ nativeId: _, path: __, ...session }) => session) };
  }

  async sessionPath(sessionId: string): Promise<string> {
    let record = this.#records.get(sessionId);
    if (!record) {
      await this.listSessions();
      record = this.#records.get(sessionId);
    }
    if (!record) throw new Error("Pi session not found");
    await this.#validatePath(record.path);
    return record.path;
  }

  async deleteSession(sessionId: string) {
    const path = await this.sessionPath(sessionId);
    await this.#validatePath(path);
    await unlink(path);
    this.#records.delete(sessionId);
  }

  async #sessionPaths() {
    const paths: string[] = [];
    let entries;
    try {
      entries = await readdir(this.#root, { withFileTypes: true });
    } catch (error) {
      if ((error as NodeJS.ErrnoException).code === "ENOENT") return paths;
      throw error;
    }
    for (const entry of entries) {
      const path = join(this.#root, entry.name);
      if (entry.isFile() && entry.name.endsWith(".jsonl")) paths.push(path);
      if (!entry.isDirectory()) continue;
      const children = await readdir(path, { withFileTypes: true });
      for (const child of children) {
        if (child.isFile() && child.name.endsWith(".jsonl")) paths.push(join(path, child.name));
      }
    }
    return paths;
  }

  async #readSession(path: string): Promise<SessionRecord | undefined> {
    try {
      const [text, details] = await Promise.all([Bun.file(path).text(), stat(path)]);
      const lines = text.split("\n");
      const header = safeRecord(JSON.parse(lines[0] ?? "{}"));
      if (header.type !== "session" || typeof header.id !== "string" || typeof header.cwd !== "string") return undefined;
      let title: string | undefined;
      let firstMessage: string | undefined;
      for (let index = 1; index < lines.length; index += 1) {
        if (!lines[index]) continue;
        const entry = safeRecord(JSON.parse(lines[index]));
        if (entry.type === "session_info" && typeof entry.name === "string" && entry.name.trim()) title = entry.name.trim();
        if (!firstMessage && entry.type === "message") {
          const message = safeRecord(entry.message);
          if (message.role === "user") firstMessage = textContent(message.content).trim();
        }
      }
      const nativeId = header.id;
      return {
        sessionId: keyFor(nativeId, path),
        nativeId,
        path,
        cwd: header.cwd,
        title: title ?? (firstMessage ? firstMessage.slice(0, 100) : "Untitled Pi session"),
        updatedAt: details.mtime.toISOString(),
        agentId: "pi",
        agentName: "Pi",
      };
    } catch (error) {
      console.warn(`[pi session index] Skipping ${path}: ${error instanceof Error ? error.message : String(error)}`);
      return undefined;
    }
  }

  async #validatePath(path: string) {
    const resolved = resolve(path);
    const details = await lstat(resolved);
    if (details.isSymbolicLink() || !details.isFile()) throw new Error("Invalid Pi session file");
    const canonicalRoot = await realpath(this.#root);
    const canonicalPath = await realpath(resolved);
    const underRoot = relative(canonicalRoot, canonicalPath);
    if (!underRoot || underRoot.startsWith(`..${sep}`) || underRoot === ".." || !canonicalPath.endsWith(".jsonl")) {
      throw new Error("Invalid Pi session path");
    }
  }
}

/** Adapts Pi's JSONL RPC protocol to normalized session updates. */
export class PiAdapter {
  readonly #piBin: string;
  readonly #callbacks: PiAdapterCallbacks;
  #child?: Bun.Subprocess<"pipe", "pipe", "pipe">;
  #pending = new Map<string, PendingRequest>();
  #nextRequestId = 0;
  #sessionId?: string;
  #sessionFile?: string;
  #currentTextId?: string;
  #currentThoughtId?: string;
  #pendingPromptError?: string;
  #disposed = false;
  #models: RpcRecord[] = [];
  #state: RpcRecord = {};

  constructor(piBin: string, callbacks: PiAdapterCallbacks) {
    this.#piBin = piBin;
    this.#callbacks = callbacks;
  }

  get sessionId() { return this.#sessionId; }
  get sessionFile() { return this.#sessionFile; }
  get isOpen() { return this.#child !== undefined; }

  async open(cwd: string, sessionPath?: string) {
    await this.close();
    this.#disposed = false;
    const args = [this.#piBin, "--mode", "rpc"];
    if (sessionPath) args.push("--session", sessionPath);
    const child = Bun.spawn(args, {
      cwd,
      stdin: "pipe",
      stdout: "pipe",
      stderr: "pipe",
      env: process.env,
    });
    this.#child = child;
    void this.#readStdout(child);
    void this.#readStderr(child);
    void child.exited.then((code) => this.#processExited(child, code));

    this.#state = await this.request({ type: "get_state" });
    const nativeId = this.#state.sessionId;
    if (typeof nativeId !== "string") throw new Error("Pi RPC did not return a session ID");
    this.#sessionFile = typeof this.#state.sessionFile === "string" ? this.#state.sessionFile : undefined;
    if (!this.#sessionFile) throw new Error("Pi RPC did not return a session file");
    this.#sessionId = keyFor(nativeId, this.#sessionFile);
    return this.#bootstrap(true);
  }

  async create(cwd: string) {
    return this.open(cwd);
  }

  async prompt(prompt: unknown[]) {
    this.#pendingPromptError = undefined;
    const message = prompt.flatMap((block) => {
      const value = safeRecord(block);
      return value.type === "text" && typeof value.text === "string" ? [value.text] : [];
    }).join("\n");
    const images = prompt.flatMap((block) => {
      const value = safeRecord(block);
      return value.type === "image" && typeof value.data === "string" && typeof value.mimeType === "string"
        ? [{ type: "image", data: value.data, mimeType: value.mimeType }]
        : [];
    });
    if (!message && images.length === 0) throw new Error("Pi requires text or image prompt content");
    await this.request({ type: "prompt", message, images: images.length ? images : undefined });
  }

  async abort() {
    await this.request({ type: "abort" });
  }

  async setConfig(configId: string, value: unknown) {
    if (configId !== "model" || typeof value !== "string") throw new Error(`Unsupported Pi configuration: ${configId}`);
    const separator = value.indexOf("/");
    if (separator < 1) throw new Error("Invalid Pi model identifier");
    await this.request({ type: "set_model", provider: value.slice(0, separator), modelId: value.slice(separator + 1) });
    this.#state = await this.request({ type: "get_state" });
    return { configOptions: this.#configOptions() };
  }

  async close() {
    const child = this.#child;
    if (!child) return;
    this.#child = undefined;
    this.#disposed = true;
    for (const pending of this.#pending.values()) {
      clearTimeout(pending.timer);
      pending.reject(new Error("Pi RPC session closed"));
    }
    this.#pending.clear();
    this.#pendingToolArgs.clear();
    child.kill("SIGTERM");
    await Promise.race([child.exited, new Promise((resolve) => setTimeout(resolve, 1_000))]);
    if (child.exitCode === null) child.kill("SIGKILL");
    this.#sessionId = undefined;
    this.#sessionFile = undefined;
  }

  async request(command: RpcRecord): Promise<RpcRecord> {
    const child = this.#child;
    if (!child) throw new Error("Pi RPC session is not open");
    const id = `pi_${++this.#nextRequestId}`;
    const payload = `${JSON.stringify({ ...command, id })}\n`;
    return new Promise((resolve, reject) => {
      const timer = setTimeout(() => {
        this.#pending.delete(id);
        reject(new Error(`Timed out waiting for Pi RPC ${String(command.type)}`));
      }, 30_000);
      this.#pending.set(id, { resolve, reject, timer });
      child.stdin.write(payload);
      void child.stdin.flush();
    });
  }

  async #bootstrap(replay: boolean) {
    const [messagesResponse, modelsResponse, commandsResponse, statsResponse] = await Promise.all([
      replay ? this.request({ type: "get_messages" }) : Promise.resolve({ messages: [] }),
      this.request({ type: "get_available_models" }),
      this.request({ type: "get_commands" }),
      this.request({ type: "get_session_stats" }),
    ]);
    this.#models = Array.isArray(modelsResponse.models) ? modelsResponse.models.map(safeRecord) : [];
    if (replay && Array.isArray(messagesResponse.messages)) this.#replay(messagesResponse.messages);
    const commands = Array.isArray(commandsResponse.commands) ? commandsResponse.commands.map(safeRecord) : [];
    this.#update({
      sessionUpdate: "available_commands_update",
      availableCommands: commands.map((command) => ({
        name: String(command.name ?? ""),
        description: typeof command.description === "string" ? command.description : "Pi command",
      })).filter((command) => command.name),
    });
    this.#emitUsage(statsResponse);
    return { sessionId: this.#sessionId, configOptions: this.#configOptions() };
  }

  #configOptions() {
    const currentModel = safeRecord(this.#state.model);
    const providers = new Map<string, RpcRecord[]>();
    for (const model of this.#models) {
      if (typeof model.provider !== "string" || typeof model.id !== "string") continue;
      const values = providers.get(model.provider) ?? [];
      values.push(model);
      providers.set(model.provider, values);
    }
    return [{
      configId: "model",
      name: "Model",
      category: "model",
      type: "select",
      currentValue: typeof currentModel.provider === "string" && typeof currentModel.id === "string"
        ? `${currentModel.provider}/${currentModel.id}`
        : "",
      options: Array.from(providers, ([provider, models]) => ({
        groupId: provider,
        name: provider,
        options: models.map((model) => ({
          value: `${provider}/${String(model.id)}`,
          name: typeof model.name === "string" ? model.name : String(model.id),
          description: `${provider}/${String(model.id)}`,
        })),
      })),
    }];
  }

  #replay(messages: unknown[]) {
    const toolTitles = new Map<string, string>();
    messages.forEach((value, index) => {
      const message = safeRecord(value);
      if (message.role === "user") {
        this.#update({ sessionUpdate: "user_message", messageId: `pi-history-${index}-user`, content: contentBlocks(message.content) });
      }
      if (message.role === "assistant" && Array.isArray(message.content)) {
        if (message.stopReason === "error") {
          this.#callbacks.error({
            phase: "prompt",
            message: typeof message.errorMessage === "string" ? message.errorMessage : "Pi model request failed",
            kind: "provider",
          });
        }
        const text = contentBlocks(message.content);
        if (text.length) this.#update({ sessionUpdate: "agent_message", messageId: `pi-history-${index}-assistant`, content: text });
        const thoughts = message.content.flatMap((part) => {
          const block = safeRecord(part);
          return block.type === "thinking" && typeof block.thinking === "string" ? [{ type: "text", text: block.thinking }] : [];
        });
        if (thoughts.length) this.#update({ sessionUpdate: "agent_thought", messageId: `pi-history-${index}-thought`, content: thoughts });
        for (const part of message.content) {
          const block = safeRecord(part);
          if (block.type !== "toolCall" || typeof block.id !== "string") continue;
          const title = typeof block.name === "string" ? block.name : "Tool call";
          toolTitles.set(block.id, title);
          this.#update({ sessionUpdate: "tool_call_update", toolCallId: block.id, title, kind: toolKind(title), status: "in_progress", rawInput: block.arguments });
        }
      }
      if (message.role === "toolResult" && typeof message.toolCallId === "string") {
        const title = typeof message.toolName === "string" ? message.toolName : toolTitles.get(message.toolCallId) ?? "Tool call";
        this.#update({
          sessionUpdate: "tool_call_update",
          toolCallId: message.toolCallId,
          title,
          kind: toolKind(title),
          status: message.isError ? "failed" : "completed",
          content: [{ type: "content", content: { type: "text", text: textContent(message.content) } }],
        });
      }
    });
  }

  #handleEvent(event: RpcRecord) {
    if (!this.#sessionId) return;
    if (event.type === "agent_start") this.#update({ sessionUpdate: "state_update", state: "running" });
    if (event.type === "agent_settled") {
      const promptError = this.#pendingPromptError;
      this.#update({ sessionUpdate: "state_update", state: "idle", stopReason: promptError ? "_error" : "end_turn" });
      if (promptError) this.#callbacks.error({ phase: "prompt", message: promptError, kind: "provider" });
      this.#pendingPromptError = undefined;
      void this.request({ type: "get_session_stats" }).then((stats) => this.#emitUsage(stats)).catch(() => {});
    }
    if (event.type === "message_start") {
      const message = safeRecord(event.message);
      if (message.role === "user") {
        this.#update({ sessionUpdate: "user_message", messageId: crypto.randomUUID(), content: contentBlocks(message.content) });
      }
      if (message.role === "assistant") {
        this.#currentTextId = crypto.randomUUID();
        this.#currentThoughtId = crypto.randomUUID();
      }
    }
    if (event.type === "message_update") {
      const delta = safeRecord(event.assistantMessageEvent);
      if (delta.type === "text_delta" && typeof delta.delta === "string") {
        this.#update({ sessionUpdate: "agent_message_chunk", messageId: this.#currentTextId ??= crypto.randomUUID(), content: { type: "text", text: delta.delta } });
      }
      if (delta.type === "thinking_delta" && typeof delta.delta === "string") {
        this.#update({ sessionUpdate: "agent_thought_chunk", messageId: this.#currentThoughtId ??= crypto.randomUUID(), content: { type: "text", text: delta.delta } });
      }
      this.#emitStreamingUsage(safeRecord(event.usage));
    }
    if (event.type === "message_end") {
      const message = safeRecord(event.message);
      if (message.role === "assistant") {
        if (message.stopReason === "error") {
          this.#pendingPromptError = typeof message.errorMessage === "string" ? message.errorMessage : "Pi model request failed";
        } else if (typeof message.stopReason === "string") {
          this.#pendingPromptError = undefined;
        }
      }
      if (message.role === "assistant" && Array.isArray(message.content)) {
        const text = contentBlocks(message.content);
        if (text.length) this.#update({ sessionUpdate: "agent_message", messageId: this.#currentTextId ??= crypto.randomUUID(), content: text });
        const thoughts = message.content.flatMap((part) => {
          const block = safeRecord(part);
          return block.type === "thinking" && typeof block.thinking === "string" ? [{ type: "text", text: block.thinking }] : [];
        });
        if (thoughts.length) this.#update({ sessionUpdate: "agent_thought", messageId: this.#currentThoughtId ??= crypto.randomUUID(), content: thoughts });
      }
    }
    if (event.type === "tool_execution_start") this.#toolEvent(event, "in_progress");
    if (event.type === "tool_execution_update") this.#toolEvent(event, "in_progress");
    if (event.type === "tool_execution_end") this.#toolEvent(event, event.isError ? "failed" : "completed");
    if (event.type === "auto_retry_start" && typeof event.errorMessage === "string") {
      this.#pendingPromptError = event.errorMessage;
    }
    if (event.type === "auto_retry_end") {
      if (event.success === true) this.#pendingPromptError = undefined;
      if (event.success === false) {
        this.#pendingPromptError = typeof event.finalError === "string" ? event.finalError : "Pi model retry failed";
      }
    }
    if (event.type === "extension_error" && typeof event.error === "string") {
      this.#callbacks.error({ phase: "extension", message: event.error, kind: "internal", details: event });
    }
    if (event.type === "extension_ui_request" && event.method === "notify" && typeof event.message === "string") {
      this.#callbacks.toast(event.message);
    }
  }

  readonly #pendingToolArgs = new Map<string, { path?: string }>();

  #toolEvent(event: RpcRecord, status: string) {
    if (typeof event.toolCallId !== "string") return;
    const name = typeof event.toolName === "string" ? event.toolName : "Tool call";
    const args = safeRecord(event.args);
    // End/update events carry no args; remember the start-event path so the
    // result below can still be attributed to a file.
    if (status === "in_progress" && typeof args.path === "string") {
      this.#pendingToolArgs.set(event.toolCallId, { path: args.path });
    }
    const result = safeRecord(event.result ?? event.partialResult);
    const details = safeRecord(result.details);
    const update: Record<string, unknown> = {
      sessionUpdate: "tool_call_update",
      toolCallId: event.toolCallId,
      title: name,
      kind: toolKind(name),
      status,
    };
    // Never send undefined rawInput: the frontend merges patches over the
    // stored tool call and undefined would wipe the start-event args.
    if (Object.keys(args).length > 0) update.rawInput = event.args;
    const items: Array<Record<string, unknown>> = [];
    if (result.content) {
      items.push({ type: "content", content: { type: "text", text: textContent(result.content) } });
    }
    // Pi edit results carry the unified diff under result.details.patch;
    // forward it in the patch shape the frontend diff viewer parses.
    const patchText = typeof details.patch === "string" && details.patch.trim() ? details.patch : undefined;
    if (patchText) {
      const path = typeof args.path === "string" ? args.path : this.#pendingToolArgs.get(event.toolCallId)?.path;
      items.push({
        type: "diff",
        changes: [{ operation: "modify", path }],
        patch: { text: patchText },
      });
    }
    if (items.length > 0) update.content = items;
    if (status === "completed" || status === "failed" || status === "cancelled") {
      this.#pendingToolArgs.delete(event.toolCallId);
    }
    this.#update(update);
  }

  #emitStreamingUsage(usage: RpcRecord) {
    const model = safeRecord(this.#state.model);
    const used = [usage.input, usage.output, usage.cacheRead, usage.cacheWrite]
      .reduce<number>((total, value) => total + (typeof value === "number" ? value : 0), 0);
    if (used > 0 && typeof model.contextWindow === "number") {
      const cost = safeRecord(usage.cost);
      this.#update({ sessionUpdate: "usage_update", used, size: model.contextWindow, cost: typeof cost.total === "number" ? { amount: cost.total, currency: "USD" } : undefined });
    }
  }

  #emitUsage(stats: RpcRecord) {
    const context = safeRecord(stats.contextUsage);
    if (typeof context.contextWindow !== "number") return;
    this.#update({
      sessionUpdate: "usage_update",
      used: typeof context.tokens === "number" ? context.tokens : 0,
      size: context.contextWindow,
      cost: typeof stats.cost === "number" ? { amount: stats.cost, currency: "USD" } : undefined,
    });
  }

  #update(update: Record<string, unknown>) {
    if (this.#sessionId) this.#callbacks.update(this.#sessionId, update);
  }

  async #readStdout(child: Bun.Subprocess<"pipe", "pipe", "pipe">) {
    const decoder = new TextDecoder();
    let buffer = "";
    for await (const chunk of child.stdout) {
      buffer += decoder.decode(chunk, { stream: true });
      while (true) {
        const newline = buffer.indexOf("\n");
        if (newline < 0) break;
        const line = buffer.slice(0, newline).replace(/\r$/, "");
        buffer = buffer.slice(newline + 1);
        if (line && this.#child === child) this.#handleLine(line);
      }
    }
  }

  #handleLine(line: string) {
    let value: RpcRecord;
    try { value = safeRecord(JSON.parse(line)); } catch { return; }
    if (value.type === "response" && typeof value.id === "string") {
      const pending = this.#pending.get(value.id);
      if (!pending) return;
      clearTimeout(pending.timer);
      this.#pending.delete(value.id);
      if (value.success === false) pending.reject(new Error(typeof value.error === "string" ? value.error : "Pi RPC request failed"));
      else pending.resolve(safeRecord(value.data));
      return;
    }
    this.#handleEvent(value);
  }

  async #readStderr(child: Bun.Subprocess<"pipe", "pipe", "pipe">) {
    const decoder = new TextDecoder();
    for await (const chunk of child.stderr) {
      const text = decoder.decode(chunk, { stream: true }).trimEnd();
      if (text) console.error(`[pi rpc ${child.pid}] ${text}`);
    }
  }

  #processExited(child: Bun.Subprocess<"pipe", "pipe", "pipe">, code: number) {
    if (this.#child !== child) return;
    this.#child = undefined;
    for (const pending of this.#pending.values()) {
      clearTimeout(pending.timer);
      pending.reject(new Error(`Pi RPC exited with code ${code}`));
    }
    this.#pending.clear();
    this.#pendingToolArgs.clear();
    if (!this.#disposed) {
      this.#callbacks.error({
        phase: "process",
        message: `Pi RPC exited with code ${code}`,
        kind: "connection",
        details: { exitCode: code },
      });
    }
    this.#sessionId = undefined;
    this.#sessionFile = undefined;
  }
}

function toolKind(name: string) {
  const normalized = name.toLowerCase();
  if (normalized === "bash" || normalized.includes("terminal")) return "execute";
  if (normalized.includes("read")) return "read";
  if (normalized.includes("edit") || normalized.includes("write")) return "edit";
  if (normalized.includes("delete")) return "delete";
  if (normalized.includes("search") || normalized === "grep" || normalized === "find") return "search";
  return "other";
}
