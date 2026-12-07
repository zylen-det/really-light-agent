type OpenCodeSession = {
  id?: unknown;
  title?: unknown;
  location?: { directory?: unknown } | null;
  time?: { updated?: unknown } | null;
};

type SessionPage = {
  data?: unknown;
  cursor?: { next?: unknown } | null;
};

export type IndexedSession = {
  sessionId: string;
  cwd: string;
  title?: string;
  updatedAt?: string;
  agentId: "opencode";
  agentName: "OpenCode";
};

export const openCodeSessionKey = (nativeId: string) => `opencode:${nativeId}`;
export const openCodeNativeSessionId = (sessionId: string) => {
  if (!sessionId.startsWith("opencode:") || sessionId.length === "opencode:".length) throw new Error("Invalid OpenCode session ID");
  return sessionId.slice("opencode:".length);
};

const STARTUP_TIMEOUT_MS = 20_000;
const PAGE_SIZE = 100;

/**
 * OpenCode's ACP session/list is scoped to the project from which `opencode acp`
 * was started. Its loopback HTTP server exposes the agent-wide session index,
 * so keep one private server for global discovery while ACP remains responsible
 * for loading and interacting with the selected session.
 */
export class OpenCodeSessionIndex {
  readonly #child: Bun.Subprocess<"ignore", "pipe", "pipe">;
  readonly #authorization: string;
  readonly #baseUrl: Promise<string>;
  #resolveBaseUrl!: (url: string) => void;
  #rejectBaseUrl!: (error: Error) => void;
  #settled = false;
  #disposed = false;

  constructor(opencodeBin: string) {
    const username = "agents-webui";
    const password = crypto.randomUUID();
    this.#authorization = `Basic ${btoa(`${username}:${password}`)}`;
    this.#baseUrl = new Promise<string>((resolve, reject) => {
      this.#resolveBaseUrl = resolve;
      this.#rejectBaseUrl = reject;
    });

    this.#child = Bun.spawn([opencodeBin, "serve", "--hostname", "127.0.0.1", "--port", "0"], {
      stdin: "ignore",
      stdout: "pipe",
      stderr: "pipe",
      env: {
        ...process.env,
        OPENCODE_SERVER_USERNAME: username,
        OPENCODE_SERVER_PASSWORD: password,
      },
    });

    void this.#readOutput();
    void this.#drainStderr();
    void this.#child.exited.then((code) => {
      if (!this.#disposed) this.#rejectStartup(new Error(`OpenCode session index exited with code ${code}`));
    });
    setTimeout(() => this.#rejectStartup(new Error("Timed out starting OpenCode global session index")), STARTUP_TIMEOUT_MS);
  }

  async listSessions(): Promise<{ sessions: IndexedSession[] }> {
    const baseUrl = await this.#baseUrl;
    const sessions: IndexedSession[] = [];
    let cursor: string | undefined;

    do {
      const url = new URL("/api/session", baseUrl);
      url.searchParams.set("limit", String(PAGE_SIZE));
      if (cursor) url.searchParams.set("cursor", cursor);
      const response = await fetch(url, { headers: { Authorization: this.#authorization } });
      if (!response.ok) throw new Error(`OpenCode global session list failed: HTTP ${response.status}`);
      const page = await response.json() as SessionPage;
      if (!Array.isArray(page.data)) throw new Error("OpenCode global session list returned an invalid payload");

      for (const value of page.data) {
        const session = toIndexedSession(value);
        if (session) sessions.push(session);
      }
      cursor = typeof page.cursor?.next === "string" && page.cursor.next ? page.cursor.next : undefined;
    } while (cursor);

    return { sessions };
  }

  async deleteSession(sessionId: string) {
    const baseUrl = await this.#baseUrl;
    const nativeId = openCodeNativeSessionId(sessionId);
    const sessions = await this.listSessions();
    const session = sessions.sessions.find((candidate) => candidate.sessionId === sessionId);
    if (!session) throw new Error("OpenCode session not found");
    const url = new URL(`/session/${encodeURIComponent(nativeId)}`, baseUrl);
    url.searchParams.set("directory", session.cwd);
    const response = await fetch(url, { method: "DELETE", headers: { Authorization: this.#authorization } });
    if (!response.ok) throw new Error(`OpenCode session deletion failed: HTTP ${response.status}`);
  }

  dispose() {
    if (this.#disposed) return;
    this.#disposed = true;
    this.#rejectStartup(new Error("OpenCode global session index stopped"));
    this.#child.kill();
  }

  async #readOutput() {
    const decoder = new TextDecoder();
    let output = "";
    for await (const chunk of this.#child.stdout) {
      output += decoder.decode(chunk, { stream: true });
      const match = output.match(/opencode server listening on (http:\/\/[^\s]+)/);
      if (match?.[1]) this.#resolveStartup(match[1]);
      if (output.length > 16_384) output = output.slice(-8_192);
    }
    output += decoder.decode();
    const match = output.match(/opencode server listening on (http:\/\/[^\s]+)/);
    if (match?.[1]) this.#resolveStartup(match[1]);
  }

  async #drainStderr() {
    const decoder = new TextDecoder();
    for await (const chunk of this.#child.stderr) {
      const message = decoder.decode(chunk, { stream: true }).trimEnd();
      if (message) console.error(`[opencode session index] ${message}`);
    }
  }

  #resolveStartup(url: string) {
    if (this.#settled) return;
    this.#settled = true;
    this.#resolveBaseUrl(url);
  }

  #rejectStartup(error: Error) {
    if (this.#settled) return;
    this.#settled = true;
    this.#rejectBaseUrl(error);
  }
}

export function toIndexedSession(value: unknown): IndexedSession | undefined {
  if (value === null || typeof value !== "object") return undefined;
  const session = value as OpenCodeSession;
  const directory = session.location?.directory;
  if (typeof session.id !== "string" || typeof directory !== "string") return undefined;
  const updated = session.time?.updated;
  return {
    sessionId: openCodeSessionKey(session.id),
    cwd: directory,
    title: typeof session.title === "string" ? session.title : undefined,
    updatedAt: typeof updated === "number" && Number.isFinite(updated) ? new Date(updated).toISOString() : undefined,
    agentId: "opencode",
    agentName: "OpenCode",
  };
}
