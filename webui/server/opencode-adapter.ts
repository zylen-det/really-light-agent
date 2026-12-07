import * as acp from "@agentclientprotocol/sdk";
import type {
  CreateElicitationRequest,
  CreateElicitationResponse,
  InitializeResponse,
  RequestPermissionRequest,
  RequestPermissionResponse,
} from "@agentclientprotocol/sdk";

export type OpenCodeAdapterCallbacks = {
  sessionUpdate(notification: acp.SessionNotification): void;
  requestPermission(request: RequestPermissionRequest): Promise<RequestPermissionResponse>;
  requestElicitation(request: CreateElicitationRequest): Promise<CreateElicitationResponse>;
  toast(message: string): void;
  closed(message: string): void;
};

/**
 * Owns the OpenCode ACP child process and exposes a small, transport-neutral
 * API to AgentBridge. Protocol/version translation stays outside this class.
 */
export class OpenCodeAdapter {
  readonly #child: Bun.PipedSubprocess;
  readonly #connection: acp.ClientConnection;
  readonly #callbacks: OpenCodeAdapterCallbacks;
  #initializeResponse?: InitializeResponse;
  #disposed = false;
  #closedReported = false;

  constructor(opencodeBin: string, callbacks: OpenCodeAdapterCallbacks) {
    this.#callbacks = callbacks;
    this.#child = Bun.spawn([opencodeBin, "acp"], {
      cwd: process.cwd(),
      stdin: "pipe",
      stdout: "pipe",
      stderr: "pipe",
      env: process.env,
    });

    const outgoing = new WritableStream<Uint8Array>({
      write: async (chunk) => {
        this.#child.stdin.write(chunk);
        await this.#child.stdin.flush();
      },
      close: () => { this.#child.stdin.end(); },
    });
    const stream = acp.ndJsonStream(outgoing, this.#child.stdout);
    const client = acp
      .client({ name: "acp-agent-webui" })
      .onRequest(acp.methods.client.session.requestPermission, ({ params }) => callbacks.requestPermission(params))
      .onRequest(acp.methods.client.elicitation.create, ({ params }) => callbacks.requestElicitation(params))
      .onNotification(acp.methods.client.session.update, ({ params }) => callbacks.sessionUpdate(params))
      .onNotification(acp.methods.client.elicitation.complete, ({ params }) => {
        callbacks.toast(`Elicitation completed: ${params.elicitationId}`);
      });
    this.#connection = client.connect(stream);

    void this.#readStderr();
    void this.#connection.closed.then(() => this.#reportClosed("OpenCode ACP connection closed"));
    void this.#child.exited.then((exitCode) => this.#reportClosed(`OpenCode ACP exited with code ${exitCode}`));
  }

  get canLoadSession() {
    return this.#initializeResponse?.agentCapabilities?.loadSession === true;
  }

  async initialize(info: { name?: string; version?: string }) {
    this.#initializeResponse = await this.#connection.agent.request(acp.methods.agent.initialize, {
      protocolVersion: acp.PROTOCOL_VERSION,
      clientInfo: {
        name: info.name ?? "acp-agent-webui",
        version: info.version ?? "0.1.0",
      },
      clientCapabilities: {
        session: { configOptions: { boolean: {} } },
        plan: {},
        elicitation: { form: {} },
      },
    });
    return this.#initializeResponse;
  }

  newSession(params: acp.NewSessionRequest) {
    return this.#connection.agent.request(acp.methods.agent.session.new, params);
  }

  loadSession(params: acp.LoadSessionRequest) {
    return this.#connection.agent.request(acp.methods.agent.session.load, params);
  }

  resumeSession(params: acp.ResumeSessionRequest) {
    return this.#connection.agent.request(acp.methods.agent.session.resume, params);
  }

  closeSession(sessionId: string) {
    return this.#connection.agent.request(acp.methods.agent.session.close, { sessionId });
  }

  prompt(sessionId: string, prompt: never[]) {
    return this.#connection.agent.request(acp.methods.agent.session.prompt, { sessionId, prompt });
  }

  cancel(sessionId: string) {
    return this.#connection.agent.notify(acp.methods.agent.session.cancel, { sessionId });
  }

  setConfigOption(sessionId: string, configId: string, value: string | boolean) {
    return typeof value === "boolean"
      ? this.#connection.agent.request(acp.methods.agent.session.setConfigOption, {
          sessionId,
          configId,
          type: "boolean",
          value,
        })
      : this.#connection.agent.request(acp.methods.agent.session.setConfigOption, {
          sessionId,
          configId,
          value,
        });
  }

  close() {
    if (this.#disposed) return;
    this.#disposed = true;
    this.#connection.close();
    this.#child.kill();
  }

  #reportClosed(message: string) {
    if (this.#disposed || this.#closedReported) return;
    this.#closedReported = true;
    this.#callbacks.closed(message);
  }

  async #readStderr() {
    const decoder = new TextDecoder();
    for await (const chunk of this.#child.stderr) {
      const text = decoder.decode(chunk, { stream: true }).trimEnd();
      if (text) console.error(`[opencode acp ${this.#child.pid}] ${text}`);
    }
  }
}
